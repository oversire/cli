package verify

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxFilesTar   = 200 << 20        // the tar of the files that are not in a commit
	noAnswerFor   = 90 * time.Second // then the run stays here
	followWait    = 30 * time.Second
	deletedList   = ".oversire-deleted"
	hiddenPrefix  = "refs/oversire/verify/"
	handBackLines = 20 // the lines of the member log that the asker keeps after a hand back
	handBackPages = 4  // the log pages that the asker reads for them
)

// errNoFreeSlot marks a refusal that permits a new try.
var errNoFreeSlot = errors.New("No free slot.")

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
	lay, err := slotLayout(in.Root, in.Linked)
	if err != nil {
		return here("%v", err)
	}
	mainBase, mainTip, err := b.push(ctx, in, base, token, l.run.Key)
	if err != nil {
		return here("The push to %s failed: %v", machine, err)
	}
	linkBase := make([][2]string, len(lay.Links))
	for n, ln := range lay.Links {
		ref := linkRef(l.run.Key, n+1)
		linkBase[n][0], linkBase[n][1] = b.baseBranch(ctx, ln.Root)
		if err := b.pushRef(ctx, ln.Root, ln.Repo, ln.Head, ref, base, token, baseSpec(linkBase[n][1], ref)); err != nil {
			return here("The push of the link %s to %s failed: %v", ln.Path, machine, err)
		}
	}
	// tars[0] is the main repo, tars[n] link n; "" means no files.
	tars := make([]string, len(lay.Links)+1)
	defer func() {
		for _, p := range tars {
			if p != "" {
				os.Remove(p)
			}
		}
	}()
	if !in.Clean || len(in.Ignored) > 0 {
		if tars[0], err = b.packFiles(ctx, in.Root, slices.Sorted(maps.Keys(in.Ignored))); err != nil {
			return here("%v", err)
		}
	}
	for n, ln := range lay.Links {
		if !ln.Clean {
			if tars[n+1], err = b.packFiles(ctx, ln.Root, nil); err != nil {
				return here("%v", err)
			}
		}
	}
	b.mu.Lock()
	run := l.run
	b.mu.Unlock()
	rem := wire.VerifyRemote{Run: run, Argv: remoteArgv(in, l.argv), Env: l.remoteEnv, Head: in.Head, Files: tars[0] != "", Fresh: l.fresh}
	if mainTip != "" {
		rem.Base, rem.BaseHead = mainBase, mainTip
	}
	rem.Prepare = b.prepareCommand(ctx, run.Repo)
	rem.Run.Dir = cmp.Or(filepath.ToSlash(in.Dir), ".") // the folder in the repo
	if len(lay.Links) > 0 {
		rem.Path = lay.Main
		for n, ln := range lay.Links {
			rem.Links = append(rem.Links, wire.VerifyRemoteLink{Repo: ln.Repo, Path: ln.Path, Head: ln.Head, Files: tars[n+1] != "", Base: linkBase[n][0], BaseHead: linkBase[n][1]})
		}
	}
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
	_, err = doJSON(cctx, client, http.MethodPost, base+"/v1/verify/remote", nil, token, false, rem, &accepted)
	cancel()
	if err != nil {
		var se *statusError
		refused := errors.As(err, &se) && se.Status/100 == 4
		switch {
		case refused && se.Status == http.StatusConflict && se.Text == errNoFreeSlot.Error():
			return here("%s said: %w", machine, errNoFreeSlot)
		case refused && se.Status == http.StatusConflict:
			return here("%s said: %s", machine, se.Text)
		case !refused:
			b.cancelRemote(base, token, id) // the target can have the run
		}
		return here("%s did not take the run: %v", machine, err)
	}
	files := base + "/v1/verify/remote/" + url.PathEscape(id) + "/files"
	if tars[0] != "" {
		if err := b.putFiles(ctx, files, token, tars[0]); err != nil {
			b.cancelRemote(base, token, id)
			return here("The files did not reach %s: %v", machine, err)
		}
	}
	for n, ln := range lay.Links {
		if tars[n+1] == "" {
			continue
		}
		if err := b.putFiles(ctx, files+"?link="+strconv.Itoa(n+1), token, tars[n+1]); err != nil {
			b.cancelRemote(base, token, id)
			return here("The files of the link %s did not reach %s: %v", ln.Path, machine, err)
		}
	}
	return b.followRemote(ctx, l, base, token)
}

// remoteArgv makes argv fit the member. An absolute command inside the repo becomes a path relative to the folder of the run.
func remoteArgv(in Input, argv []string) []string {
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return argv
	}
	if inside, err := filepath.Rel(in.Root, argv[0]); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return argv
	}
	rel, err := filepath.Rel(runDir(in.Root, in.Dir), argv[0])
	if err != nil {
		return argv
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, "../") {
		rel = "./" + rel
	}
	return append([]string{rel}, argv[1:]...)
}

// prepareCommand gives the prepare command of a repo from the Verify settings. An error gives "": the run goes without it.
func (b *Broker) prepareCommand(ctx context.Context, repo string) string {
	if b.o.Prepare == nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd, err := b.o.Prepare(cctx, repo)
	if err != nil {
		b.log.Debug("verify: cannot read the prepare command", "repo", repo, "err", err)
	}
	return strings.TrimSpace(cmd)
}

// pushBuffer is the http.postBuffer of a push. A pack up to this size goes with a Content-Length:
// git 2.44.0 on the system libcurl of macOS sends an empty chunked body. The target spools a larger pack.
const pushBuffer = "67108864"

// push sends the commit of the main repo to the hidden ref of the mirror checkout on the target.
// It sends the tip of the default branch too, and gives its name and tip.
func (b *Broker) push(ctx context.Context, in Input, base, token, key string) (branch, tip string, err error) {
	branch, tip = b.baseBranch(ctx, in.Root)
	ref := hiddenPrefix + key
	return branch, tip, b.pushRef(ctx, in.Root, in.Repo, in.Head, ref, base, token, baseSpec(tip, ref))
}

// linkRef is the hidden ref of link n (from 1) of a run.
func linkRef(key string, n int) string {
	return hiddenPrefix + key + "-" + strconv.Itoa(n)
}

// baseRef is the hidden ref of the base branch that goes with ref.
func baseRef(ref string) string { return ref + "-base" }

// tagPrefix is the start of the hidden refs of the tags that go with ref.
func tagPrefix(ref string) string { return ref + "-tag/" }

// baseSpec is the extra refspec that sends the base tip with the commit of ref. No tip gives "".
func baseSpec(tip, ref string) string {
	if tip == "" {
		return ""
	}
	return tip + ":" + baseRef(ref)
}

// baseBranch gives the default branch of the repo at root and its tip: the branch of origin/HEAD, else main, else master.
// A local branch wins over the branch of origin. A repo with no default branch gives "".
func (b *Broker) baseBranch(ctx context.Context, root string) (name, tip string) {
	git := b.keyer.git
	var names []string
	if out, err := git.Run(ctx, root, nil, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		names = append(names, strings.TrimPrefix(strings.TrimSpace(out), "origin/"))
	}
	names = append(names, "main", "master")
	for _, n := range names {
		for _, ref := range []string{"refs/heads/" + n, "refs/remotes/origin/" + n} {
			if tip, err := git.Run(ctx, root, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil && hexRe.MatchString(tip) {
				return n, tip
			}
		}
	}
	return "", ""
}

// pushRef sends head from the repo at root to ref of the mirror of repo on the target. Each extra refspec goes in the same push.
// The token goes in the env, never in argv.
func (b *Broker) pushRef(ctx context.Context, root, repo, head, ref, base, token string, extra ...string) error {
	owner, name := repoPath(repo)
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer " + token,
		"GIT_CONFIG_KEY_1=http.postBuffer", "GIT_CONFIG_VALUE_1=" + pushBuffer}
	args := []string{"push", "--no-verify", "--force", base + "/v1/verify/git/" + owner + "/" + name + ".git", head + ":" + ref}
	for _, spec := range extra {
		if spec != "" {
			args = append(args, spec)
		}
	}
	// The nearest version tag goes too, so git describe works on the target.
	if tag, err := b.keyer.git.Run(ctx, root, nil, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", head); err == nil {
		args = append(args, "refs/tags/"+tag+":"+tagPrefix(ref)+tag)
	}
	_, err := b.keyer.git.Run(ctx, root, env, args...)
	return err
}

// ignoredMark is the PAX record on a tar entry of a file that git ignores. The target tells these files in its log.
const ignoredMark = "OVERSIRE.ignored"

// packFiles makes a tar of the files of the repo at root that are not in the commit: the changed and the new files, and the list of deleted paths.
// ignored are more paths that go, with the same checks.
func (b *Broker) packFiles(ctx context.Context, root string, ignored []string) (string, error) {
	git := b.keyer.git
	changed, err := git.Run(ctx, root, nil, "diff", "--no-renames", "--name-status", "-z", "HEAD")
	if err != nil {
		return "", err
	}
	others, err := git.Run(ctx, root, nil, "ls-files", "--others", "--exclude-standard", "-z")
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
		// The target installs its own packages, and it refuses a link that goes outside.
		if p != "" && !(path.Base(p) == "node_modules" && linksOutside(root, p)) {
			present = append(present, p)
		}
	}
	mark := map[string]bool{}
	for _, p := range ignored {
		if !slices.Contains(present, p) {
			present = append(present, p)
		}
		mark[p] = true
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
		full := filepath.Join(root, filepath.FromSlash(p))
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
		if mark[p] {
			hdr.PAXRecords = map[string]string{ignoredMark: "1"}
		}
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

// linksOutside tells that rel is a symlink whose target is not in root.
func linksOutside(root, rel string) bool {
	full := filepath.Join(root, filepath.FromSlash(rel))
	dst, err := os.Readlink(full)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dst) {
		dst = filepath.Join(filepath.Dir(full), dst)
	}
	in, err := filepath.Rel(root, dst)
	return err != nil || !filepath.IsLocal(in)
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
	// The first read does not wait: a run that started before it shows at once.
	query := url.Values{}
	for {
		var r wire.VerifyRun
		cctx, cancel := context.WithTimeout(ctx, followWait+callTimeout)
		_, err := doJSON(cctx, b.place.client, http.MethodGet, base+"/v1/verify/runs/"+url.PathEscape(id), query, token, false, nil, &r)
		cancel()
		query.Set("wait", followWait.String())
		var se *statusError
		switch {
		case ctx.Err() != nil:
			b.cancelRemote(base, token, id)
			return ctx.Err()
		case err == nil:
			last = b.clock()
			if r.EnvFault != "" {
				tail := b.remoteTail(ctx, base, token, id, handBackLines)
				b.mu.Lock()
				l.preface = tail
				b.mu.Unlock()
				b.place.NoteHandBack(machine, l.run.Repo, r.EnvFault)
				return fmt.Errorf("Ran here. %s could not run it: %s", machine, r.Reason)
			}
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

// remoteTail reads the log of a run on a member and gives its last lines, with a header. An error gives "".
func (b *Broker) remoteTail(ctx context.Context, base, token, id string, lines int) string {
	var data string
	var after int64
	for range handBackPages {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		var lg wire.VerifyLog
		_, err := doJSON(cctx, b.place.client, http.MethodGet, base+"/v1/verify/runs/"+url.PathEscape(id)+"/log", url.Values{"after": {fmt.Sprint(after)}}, token, false, nil, &lg)
		cancel()
		if err != nil {
			return ""
		}
		data += lg.Data
		if lg.Data == "" || lg.Done {
			break
		}
		after = lg.Next
	}
	if strings.TrimSpace(data) == "" {
		return ""
	}
	b.mu.Lock()
	machine := ""
	if l := b.live[id]; l != nil {
		machine = l.remote
	}
	b.mu.Unlock()
	all := strings.Split(strings.TrimRight(data, "\n"), "\n")
	return fmt.Sprintf("--- %s could not run it. Its log: ---\n%s", machine, strings.Join(all[max(0, len(all)-lines):], "\n"))
}

// cancelRemote tells the target to stop a run. It does not wait for the answer.
func (b *Broker) cancelRemote(base, token, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	_, _ = doJSON(ctx, b.place.client, http.MethodPost, base+"/v1/verify/remote/"+url.PathEscape(id)+"/cancel", nil, token, false, struct{}{}, nil)
}

// mirror copies the start and the stall mark of a run on the target to the local record and to home. The target
// writes the stall row.
func (b *Broker) mirror(ctx context.Context, l *liveRun, r wire.VerifyRun) {
	if r.State != wire.VerifyRunning {
		return
	}
	b.mu.Lock()
	started := l.run.State == wire.VerifyQueued
	stall := !l.run.Stall.Equal(r.Stall)
	if !started && (l.run.State != wire.VerifyRunning || !stall) {
		b.mu.Unlock()
		return
	}
	run := l.run
	b.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	if started {
		run.State, run.StartedAt = wire.VerifyRunning, r.StartedAt
		run.UsualMs = cmp.Or(b.usual(ctx, run), r.UsualMs) // this machine has more runs of the command
	}
	run.Stall = r.Stall
	b.mu.Lock()
	l.run = run
	b.mu.Unlock()
	if err := b.ledger.Update(ctx, run); err != nil {
		b.log.Warn("verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.publish(ctx, run)
	b.poke(l)
}

// endRemote writes the end of a run that the target has run.
func (b *Broker) endRemote(ctx context.Context, l *liveRun, r wire.VerifyRun) {
	b.mu.Lock()
	run := l.run
	run.State, run.StartedAt, run.EndedAt, run.DurationMs, run.Exit = r.State, r.StartedAt, r.EndedAt, r.DurationMs, r.Exit
	run.FailedTests, run.Spans, run.Machine, run.Waiters = r.FailedTests, r.Spans, cmp.Or(r.Machine, l.remote), 0
	run.FromDir, run.Dir = run.Dir, r.Dir
	run.Reason = cmp.Or(r.Reason, run.Reason)
	b.mu.Unlock()
	b.finish(context.WithoutCancel(ctx), l, run)
}

// remoteLog reads the log of a run from the machine that runs it.
func (b *Broker) remoteLog(ctx context.Context, run wire.VerifyRun, after, tail int64, wait time.Duration) (wire.VerifyLog, error) {
	b.mu.Lock()
	live := b.live[run.ID] != nil
	b.mu.Unlock()
	if base, token, ok := b.place.Endpoint(run.Machine); ok {
		q := url.Values{"after": {fmt.Sprint(after)}, "wait": {wait.String()}}
		if tail > 0 {
			q.Set("tail", fmt.Sprint(tail))
		}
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
