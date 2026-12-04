package verify

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxFilesTar  = 200 << 20        // the tar of the files that are not in a commit
	noAnswerFor  = 90 * time.Second // then the run stays here
	followWait   = 30 * time.Second
	deletedList  = ".oversire-deleted"
	hiddenPrefix = "refs/oversire/verify/"
)

// repoPath gives the folder of a repo on a target: owner/name, or _/name for a repo with no origin.
func repoPath(repo string) (owner, name string) {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
				return r
			}
			return '_'
		}, s)
	}
	owner, name, _ = strings.Cut(repo, "/")
	if name == "" {
		owner, name = "_", owner
	}
	owner, name = clean(owner), strings.TrimSuffix(clean(name), ".git")
	if strings.Trim(owner, ".") == "" {
		owner = "_"
	}
	if strings.Trim(name, ".") == "" {
		name = "_"
	}
	return owner, name
}

// runRemote runs a placed run on its machine and follows it. It gives nil when the run has ended there.
// An error means that the run did not start or was lost: the caller runs it here and notes the text as the reason.
func (b *Broker) runRemote(ctx context.Context, l *liveRun) error {
	machine := l.remote
	base, token, ok := b.place.Endpoint(machine)
	if !ok {
		return fmt.Errorf("Ran here. %s has no address.", machine)
	}
	here := func(format string, a ...any) error { return fmt.Errorf("Ran here. "+format, a...) }
	in, id := l.in, l.run.ID
	if err := b.push(ctx, in, base, token, l.run.Key); err != nil {
		return here("The push to %s failed: %v", machine, err)
	}
	var tarPath string
	if !in.Clean {
		p, err := b.packFiles(ctx, in)
		if err != nil {
			return here("%v", err)
		}
		tarPath = p
		defer os.Remove(p)
	}
	b.mu.Lock()
	run := l.run
	b.mu.Unlock()
	rem := wire.VerifyRemote{Run: run, Argv: l.argv, Env: l.remoteEnv, Head: in.Head, Files: tarPath != ""}
	rem.Run.Dir = cmp.Or(filepath.ToSlash(in.Dir), ".") // the folder in the repo
	client := b.place.client
	// The target can install the pins before it answers.
	post := callTimeout
	if len(l.install) > 0 || slices.ContainsFunc(run.Toolchains, func(p wire.VerifyToolchain) bool {
		return p.Name == "go" && (p.Source == "go.mod" || p.Source == "go.work")
	}) {
		post += installTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, post)
	var accepted wire.VerifyRun
	_, err := doJSON(cctx, client, http.MethodPost, base+"/v1/verify/remote", nil, token, false, rem, &accepted)
	cancel()
	if err != nil {
		var se *statusError
		if errors.As(err, &se) && se.Status == http.StatusConflict {
			return here("%s said: %s", machine, se.Text)
		}
		return here("%s did not take the run: %v", machine, err)
	}
	if tarPath != "" {
		if err := b.putFiles(ctx, base+"/v1/verify/remote/"+url.PathEscape(id)+"/files", token, tarPath); err != nil {
			b.cancelRemote(base, token, id)
			return here("The files did not reach %s: %v", machine, err)
		}
	}
	return b.followRemote(ctx, l, base, token)
}

// pushBuffer is the http.postBuffer of a push. A pack up to this size goes with a Content-Length:
// git 2.44.0 on the system libcurl of macOS sends an empty chunked body. The target spools a larger pack.
const pushBuffer = "67108864"

// push sends the commit to the hidden ref of the mirror checkout on the target. The token goes in the env, never in argv.
func (b *Broker) push(ctx context.Context, in Input, base, token, key string) error {
	owner, name := repoPath(in.Repo)
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer " + token,
		"GIT_CONFIG_KEY_1=http.postBuffer", "GIT_CONFIG_VALUE_1=" + pushBuffer}
	_, err := b.keyer.git.Run(ctx, in.Root, env, "push", "--no-verify", "--force", base+"/v1/verify/git/"+owner+"/"+name+".git", in.Head+":"+hiddenPrefix+key)
	return err
}

// packFiles makes a tar of the files that are not in the commit: the changed and the new files, and the list of deleted paths.
func (b *Broker) packFiles(ctx context.Context, in Input) (string, error) {
	git := b.keyer.git
	changed, err := git.Run(ctx, in.Root, nil, "diff", "--no-renames", "--name-status", "-z", "HEAD")
	if err != nil {
		return "", err
	}
	others, err := git.Run(ctx, in.Root, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	var present, deleted []string
	toks := strings.Split(strings.TrimRight(changed, "\x00"), "\x00")
	for i := 0; i+1 < len(toks); i += 2 {
		if strings.HasPrefix(toks[i], "D") {
			deleted = append(deleted, toks[i+1])
		} else {
			present = append(present, toks[i+1])
		}
	}
	for _, p := range strings.Split(others, "\x00") {
		if p != "" {
			present = append(present, p)
		}
	}
	if b.o.TmpDir != "" {
		if err := os.MkdirAll(b.o.TmpDir, 0o700); err != nil {
			return "", err
		}
	}
	f, err := os.CreateTemp(b.o.TmpDir, "verify-files-*.tar")
	if err != nil {
		return "", err
	}
	tw, total := tar.NewWriter(f), int64(0)
	fail := func(err error) (string, error) {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	for _, p := range present {
		if strings.ContainsAny(p, "\n") {
			return fail(errors.New("A file name has a line break."))
		}
		full := filepath.Join(in.Root, filepath.FromSlash(p))
		info, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			deleted = append(deleted, p)
			continue
		}
		if err != nil {
			return fail(err)
		}
		if info.IsDir() {
			continue // a submodule or a nested repo
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return fail(err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if hdr.Linkname, err = os.Readlink(full); err != nil {
				return fail(err)
			}
		} else if !info.Mode().IsRegular() {
			return fail(fmt.Errorf("%s is not a file.", p))
		}
		hdr.Name, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = p, 0, 0, "", ""
		if total += hdr.Size; total > maxFilesTar {
			return fail(errors.New("The changed files are over 200 MB."))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fail(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			src, err := os.Open(full)
			if err != nil {
				return fail(err)
			}
			_, err = io.Copy(tw, src)
			src.Close()
			if err != nil {
				return fail(err)
			}
		}
	}
	list := strings.Join(deleted, "\n")
	if err := tw.WriteHeader(&tar.Header{Name: deletedList, Mode: 0o600, Size: int64(len(list)), Typeflag: tar.TypeReg}); err != nil {
		return fail(err)
	}
	if _, err := io.WriteString(tw, list); err != nil {
		return fail(err)
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	return f.Name(), f.Close()
}

// putFiles uploads the tar.
func (b *Broker) putFiles(ctx context.Context, target, token, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, f)
	if err != nil {
		return err
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "application/x-tar")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := b.place.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("status %d %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	return nil
}

// followRemote waits for the run on the target and copies its state. After 90 s with no answer it gives an error.
func (b *Broker) followRemote(ctx context.Context, l *liveRun, base, token string) error {
	id, machine := l.run.ID, l.remote
	last := b.clock()
	for {
		var r wire.VerifyRun
		cctx, cancel := context.WithTimeout(ctx, followWait+callTimeout)
		_, err := doJSON(cctx, b.place.client, http.MethodGet, base+"/v1/verify/runs/"+url.PathEscape(id), url.Values{"wait": {followWait.String()}}, token, false, nil, &r)
		cancel()
		var se *statusError
		switch {
		case ctx.Err() != nil:
			b.cancelRemote(base, token, id)
			return ctx.Err()
		case err == nil:
			last = b.clock()
			if r.State.Done() {
				b.endRemote(ctx, l, r)
				return nil
			}
			b.mirror(ctx, l, r)
			continue
		case errors.As(err, &se) && se.Status == http.StatusNotFound:
			return fmt.Errorf("Ran here. %s lost the run.", machine)
		case b.clock().Sub(last) >= noAnswerFor:
			b.cancelRemote(base, token, id)
			return fmt.Errorf("Ran here. %s did not answer for %d s.", machine, int(noAnswerFor.Seconds()))
		}
		select {
		case <-b.after(time.Second):
		case <-ctx.Done():
		}
	}
}

// cancelRemote tells the target to stop a run. It does not wait for the answer.
func (b *Broker) cancelRemote(base, token, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	_, _ = doJSON(ctx, b.place.client, http.MethodPost, base+"/v1/verify/remote/"+url.PathEscape(id)+"/cancel", nil, token, false, struct{}{}, nil)
}

// mirror copies the start of a run on the target to the local record.
func (b *Broker) mirror(ctx context.Context, l *liveRun, r wire.VerifyRun) {
	b.mu.Lock()
	if l.run.State != wire.VerifyQueued || r.State != wire.VerifyRunning {
		b.mu.Unlock()
		return
	}
	l.run.State, l.run.StartedAt = wire.VerifyRunning, r.StartedAt
	run := l.run
	b.mu.Unlock()
	if err := b.ledger.Update(context.WithoutCancel(ctx), run); err != nil {
		b.log.Warn("verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.poke(l)
}

// endRemote writes the end of a run that the target has run.
func (b *Broker) endRemote(ctx context.Context, l *liveRun, r wire.VerifyRun) {
	b.mu.Lock()
	run := l.run
	run.State, run.StartedAt, run.EndedAt, run.DurationMs, run.Exit = r.State, r.StartedAt, r.EndedAt, r.DurationMs, r.Exit
	run.FailedTests, run.Dir, run.Machine, run.Waiters = r.FailedTests, r.Dir, cmp.Or(r.Machine, l.remote), 0
	run.Reason = cmp.Or(r.Reason, run.Reason)
	b.mu.Unlock()
	b.finish(context.WithoutCancel(ctx), l, run)
}

// remoteLog reads the log of a run from the machine that runs it.
func (b *Broker) remoteLog(ctx context.Context, run wire.VerifyRun, after int64, wait time.Duration) (wire.VerifyLog, error) {
	b.mu.Lock()
	live := b.live[run.ID] != nil
	b.mu.Unlock()
	if base, token, ok := b.place.Endpoint(run.Machine); ok {
		q := url.Values{"after": {fmt.Sprint(after)}, "wait": {wait.String()}}
		cctx, cancel := context.WithTimeout(ctx, wait+callTimeout)
		var lg wire.VerifyLog
		_, err := doJSON(cctx, b.place.client, http.MethodGet, base+"/v1/verify/runs/"+url.PathEscape(run.ID)+"/log", q, token, false, nil, &lg)
		cancel()
		if err == nil {
			return lg, nil
		}
		if ctx.Err() != nil {
			return wire.VerifyLog{}, ctx.Err()
		}
	}
	if !live {
		return wire.VerifyLog{}, server.Refuse(server.NotFound, "The log is on %s. It does not answer.", run.Machine)
	}
	// The target has no log yet, or does not answer. Wait a short time, then the reader asks again.
	if wait > 0 {
		select {
		case <-b.after(min(wait, time.Second)):
		case <-ctx.Done():
		}
	}
	return wire.VerifyLog{Run: run.ID, Next: after}, nil
}
