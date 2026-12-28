package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
)

// cloexecDefault is POSIX_SPAWN_CLOEXEC_DEFAULT: the child gets only the files of the file actions.
const cloexecDefault = 0x4000

// spawner has the calls of <spawn.h>. The library allocates the attributes and the file actions.
type spawner struct {
	spawn          func(pid *int32, path *byte, actions, attr *uintptr, argv, env **byte) int32
	actionsInit    func(actions *uintptr) int32
	actionsDup2    func(actions *uintptr, fd, to int32) int32
	actionsDestroy func(actions *uintptr) int32
	attrInit       func(attr *uintptr) int32
	attrFlags      func(attr *uintptr, flags int16) int32
	attrDestroy    func(attr *uintptr) int32
}

var loadSpawner = sync.OnceValue(func() *spawner { //nolint:gochecknoglobals // the functions of the system library, loaded one time
	s := &spawner{}
	for name, f := range map[string]any{
		"posix_spawn":                      &s.spawn,
		"posix_spawn_file_actions_init":    &s.actionsInit,
		"posix_spawn_file_actions_adddup2": &s.actionsDup2,
		"posix_spawn_file_actions_destroy": &s.actionsDestroy,
		"posix_spawnattr_init":             &s.attrInit,
		"posix_spawnattr_setflags":         &s.attrFlags,
		"posix_spawnattr_destroy":          &s.attrDestroy,
	} {
		purego.RegisterLibFunc(f, purego.RTLD_DEFAULT, name)
	}
	return s
})

// start starts the program path with files as its stdin, stdout and stderr.
func (s *spawner) start(path string, argv, env []string, files [3]*os.File) (*os.Process, error) {
	name, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	args, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return nil, err
	}
	vars, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return nil, err
	}
	var actions, attr uintptr
	if code := s.actionsInit(&actions); code != 0 {
		return nil, os.NewSyscallError("posix_spawn_file_actions_init", syscall.Errno(code))
	}
	defer s.actionsDestroy(&actions)
	if code := s.attrInit(&attr); code != 0 {
		return nil, os.NewSyscallError("posix_spawnattr_init", syscall.Errno(code))
	}
	defer s.attrDestroy(&attr)
	code := s.attrFlags(&attr, cloexecDefault)
	for to, f := range files {
		if code == 0 {
			code = s.actionsDup2(&actions, int32(f.Fd()), int32(to))
		}
	}
	var pid int32
	if code == 0 {
		code = s.spawn(&pid, name, &actions, &attr, unsafe.SliceData(args), unsafe.SliceData(vars))
	}
	runtime.KeepAlive(files)
	if code != 0 {
		return nil, &os.PathError{Op: "posix_spawn", Path: path, Err: syscall.Errno(code)}
	}
	return os.FindProcess(int(pid))
}

// streams opens the files of the child for the streams of cmd, and our end of each pipe.
func streams(cmd *exec.Cmd) (child, ours [3]*os.File, err error) {
	if cmd.Stdin == nil {
		child[0], err = os.Open(os.DevNull)
	} else {
		child[0], ours[0], err = os.Pipe()
	}
	for n := 1; n < 3 && err == nil; n++ {
		ours[n], child[n], err = os.Pipe()
	}
	return child, ours, err
}

func closeFiles(files [3]*os.File) {
	for _, f := range files {
		_ = f.Close() // nil, or closed before
	}
}

// run is cmd.Run through posix_spawn. Go starts a child with fork, which copies the memory map of the daemon: about
// 36 ms, and then each thread takes a page fault at its next write to each page (OVERSIRE-1497).
// It reads Path, Args, Env, Err and the three streams of cmd. The end of ctx kills the child.
func run(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	child, ours, err := streams(cmd)
	defer closeFiles(ours)
	var p *os.Process
	if err == nil {
		p, err = loadSpawner().start(cmd.Path, cmd.Args, cmd.Environ(), child)
	}
	closeFiles(child)
	if err != nil {
		return err
	}
	copies := make(chan error, 3)
	go func() {
		if cmd.Stdin == nil {
			copies <- nil
			return
		}
		_, err := io.Copy(ours[0], cmd.Stdin)
		if errors.Is(err, syscall.EPIPE) { // the child does not read all
			err = nil
		}
		copies <- errors.Join(err, ours[0].Close())
	}()
	for n, to := range []io.Writer{cmd.Stdout, cmd.Stderr} {
		go func() {
			_, err := io.Copy(to, ours[n+1])
			copies <- err
		}()
	}
	stop := context.AfterFunc(ctx, func() { _ = p.Kill() }) // an error tells that the child ended
	state, err := p.Wait()
	stop()
	err = errors.Join(err, <-copies, <-copies, <-copies)
	if state != nil && !state.Success() {
		return &exec.ExitError{ProcessState: state}
	}
	return err
}
