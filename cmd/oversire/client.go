package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"

	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
)

const clientUsage = `Usage:
  oversire client pair <host> [-] [--name M] [--port N]   pair this CLI with the daemon at host; - reads an invite code from stdin
  oversire client status [--json]                         show the paired daemon, the device and the link
  oversire client unpair                                  revoke the device of this CLI and forget the link
`

const clientHelp = `  oversire client pair <host> [-] [--name M] [--port N]
                                                       pair this CLI with the daemon at host (a machine with no daemon)
  oversire client status [--json]                      show the paired daemon, the device and the link
  oversire client unpair                               revoke the device of this CLI and forget the link
`

// The wait of the pair by request. Tests make them short.
var (
	clientPollEvery = time.Second
	clientPollMax   = 5 * time.Minute
)

// clientRenewEvery is the age of the credential after which daemonClient renews it and reads fresh bases.
const clientRenewEvery = 30 * time.Minute

// clientLink is the pair of this CLI with a daemon of the group, in <config dir>/client.json.
type clientLink struct {
	Target    string    `json:"target"` // the machine of the paired daemon
	Group     string    `json:"group"`
	Device    string    `json:"device"`
	Name      string    `json:"name"`    // the device name in the group
	Machine   string    `json:"machine"` // this machine
	Host      string    `json:"host"`    // the host of the pair command
	Port      int       `json:"port,omitempty"`
	Bases     []string  `json:"bases"`
	PairedAt  time.Time `json:"pairedAt"`
	RenewedAt time.Time `json:"renewedAt"`
}

func (c *cli) clientFile() string { return filepath.Join(c.paths.Dir, "client.json") }

// clientSecrets keeps the token: the Keychain on macOS, else <config dir>/client.token.
func (c *cli) clientSecrets() *secret.Store {
	if c.clientStore == nil {
		c.clientStore = secret.New(proc.Local{}, goruntime.GOOS, secret.Client, filepath.Join(c.paths.Dir, "client.token"), exec.LookPath)
	}
	return c.clientStore
}

// clientOn is false for a local family and with OVERSIRE_CLIENT=off.
func (c *cli) clientOn() bool {
	return !c.local && !strings.EqualFold(c.env("OVERSIRE_CLIENT"), "off")
}

func (c *cli) loadClientLink() (clientLink, bool, error) {
	var l clientLink
	if c.paths.Dir == "" {
		return l, false, nil
	}
	b, err := os.ReadFile(c.clientFile())
	if errors.Is(err, os.ErrNotExist) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	if err := json.Unmarshal(b, &l); err != nil || len(l.Bases) == 0 {
		return l, false, fmt.Errorf("%s is not valid. Remove it with: oversire client unpair", c.clientFile())
	}
	return l, true, nil
}

// clientLink gives the link and its token.
func (c *cli) clientLink() (clientLink, string, bool, error) {
	l, ok, err := c.loadClientLink()
	if !ok || err != nil {
		return l, "", ok, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	token, err := c.clientSecrets().Get(ctx, l.Device)
	if err != nil || token == "" {
		return l, "", false, fmt.Errorf("The credential of this CLI is missing. Pair again: oversire client unpair, then oversire client pair %s", l.Host)
	}
	return l, token, true, nil
}

func (c *cli) saveClientLink(l clientLink) error {
	if err := os.MkdirAll(c.paths.Dir, 0o700); err != nil {
		return err
	}
	return config.WriteJSON(c.clientFile(), l)
}

// clientTarget gives the paired daemon when commands go to it, else "".
func (c *cli) clientTarget() string {
	if !c.clientOn() {
		return ""
	}
	l, ok, _ := c.loadClientLink()
	if !ok {
		return ""
	}
	return l.Target
}

// refuseFolder stops a command that sends a folder of this machine to the paired daemon.
func (c *cli) refuseFolder() error {
	if t := c.clientTarget(); t != "" {
		return fmt.Errorf("This command uses a folder of this machine. %s cannot read it. Run it on %s.", t, t)
	}
	return nil
}

// remoteClient calls the paired daemon. It renews the credential when it is old.
func (c *cli) remoteClient(l clientLink, token string) daemonClient {
	d := daemonClient{base: l.Bases[0], alts: l.Bases[1:], http: &http.Client{Timeout: 30 * time.Second},
		token: token, target: l.Target, host: l.Host}
	d.moved = func(base string) { c.preferBase(base) }
	if c.usageNow().Sub(l.RenewedAt) > clientRenewEvery {
		d = c.renewClient(d, l)
	}
	return d
}

// preferBase puts the base that answered first in the link.
func (c *cli) preferBase(base string) {
	l, ok, err := c.loadClientLink()
	if !ok || err != nil {
		return
	}
	l.Bases = slices.DeleteFunc(l.Bases, func(b string) bool { return b == base })
	l.Bases = append([]string{base}, l.Bases...)
	_ = c.saveClientLink(l)
}

// renewClient gets the current credential and the addresses of the target. A failure keeps the old ones.
func (c *cli) renewClient(d daemonClient, l clientLink) daemonClient {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cred fleet.DeviceCredential
	if err := d.call(ctx, http.MethodPost, "/v1/group/renew", struct{}{}, &cred); err != nil {
		if c.log != nil {
			c.log.Debug("client renew", "err", err)
		}
		return d
	}
	if cred.Token != "" && cred.Token != d.token {
		if err := c.clientSecrets().Set(ctx, l.Device, cred.Token); err != nil {
			return d
		}
		d.token = cred.Token
	}
	var g fleet.Group
	if d.call(ctx, http.MethodGet, "/v1/group?devices=all", nil, &g) == nil {
		for _, m := range g.Members {
			if m.Machine == l.Target {
				l.Bases = clientBases(append([]string{d.base, fleet.Endpoint(l.Host, l.Port)}, fleet.MemberBases(m)...))
			}
		}
	}
	l.RenewedAt = c.usageNow().UTC()
	if err := c.saveClientLink(l); err == nil {
		d.base, d.alts = l.Bases[0], l.Bases[1:]
	}
	return d
}

// clientBases removes the empty and the repeated bases.
func clientBases(list []string) []string {
	var out []string
	for _, b := range list {
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

func (c *cli) client(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(clientUsage)}
	}
	switch args[0] {
	case "pair":
		return c.clientPair(ctx, args[1:])
	case "status":
		return c.clientStatus(ctx, args[1:])
	case "unpair":
		if len(args) != 1 {
			return &exitError{2, errors.New("usage: oversire client unpair")}
		}
		return c.clientUnpair(ctx)
	}
	return &exitError{2, fmt.Errorf("unknown client command %q\n\n%s", args[0], clientUsage)}
}

func (c *cli) clientPair(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("client pair", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "the name of this machine in the group")
	port := fs.Int("port", 0, "the port of the daemon at host")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) == 0 || len(pos) > 2 || len(pos) == 2 && pos[1] != "-" || pos[0] == "-" {
		return &exitError{2, errors.New("usage: oversire client pair <host> [-] [--name M] [--port N]")}
	}
	host, withCode := pos[0], len(pos) == 2
	if err := c.mayPair(ctx, host); err != nil {
		return err
	}
	code := ""
	if withCode {
		if code, err = c.inviteCode(); err != nil {
			return err
		}
	}
	base := fleet.Endpoint(host, *port)
	hc := &http.Client{Timeout: 15 * time.Second}
	info, err := c.pairTarget(ctx, hc, host, base)
	if err != nil {
		return err
	}
	machine := cmp.Or(*name, config.ShortHost())
	req := fleet.JoinRequest{Code: code, Machine: machine, Host: config.ShortHost(), Kind: fleet.DeviceCLI, Nonce: app.RandomHex(8)}
	var res fleet.JoinResult
	if withCode {
		res, err = joinByCode(ctx, hc, base, info.Machine, req)
	} else {
		res, err = c.pairByRequest(ctx, hc, host, base, info.Machine, req)
	}
	if err != nil {
		return err
	}
	l := clientLink{Target: info.Machine, Machine: machine, Host: host, Port: *port, Bases: []string{base}, PairedAt: c.usageNow().UTC()}
	l.join(res)
	if err := c.keepPair(ctx, l, res.Credential.Token); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Paired with %s as %s (device %s).\nThe commands of this CLI now go to %s. Check the link: oversire client status\n",
		l.Target, cmp.Or(l.Name, machine), l.Device, l.Target)
	return nil
}

// mayPair refuses a pair on a machine with a daemon, or with a pair.
func (c *cli) mayPair(ctx context.Context, host string) error {
	if c.localDaemonAnswers(ctx) {
		return fmt.Errorf("This machine runs a daemon. Add it to the group: oversire group ask %s", host)
	}
	if l, ok, err := c.loadClientLink(); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("This CLI is paired with %s. Unpair first: oversire client unpair", l.Target)
	}
	return nil
}

// inviteCode reads the invite code from stdin.
func (c *cli) inviteCode() (string, error) {
	line, err := bufio.NewReader(c.in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	code := strings.TrimSpace(line)
	if code == "" {
		return "", &exitError{2, errors.New("The code is empty.")}
	}
	return code, nil
}

// joinByCode joins the group of the daemon at base with an invite code.
func joinByCode(ctx context.Context, hc *http.Client, base, target string, req fleet.JoinRequest) (fleet.JoinResult, error) {
	res, err := fleet.JoinWithCode(ctx, peer.New(hc), base, req)
	if err != nil {
		if re, ok := errors.AsType[*fleet.RemoteError](err); ok && re.Code == http.StatusForbidden {
			return res, errors.New("The invite code is not valid or was used.")
		}
		return res, fmt.Errorf("%s did not take this CLI: %w", target, err)
	}
	return res, nil
}

// join takes the group, the device and the addresses of the answer of a join.
func (l *clientLink) join(res fleet.JoinResult) {
	l.Group, l.Device, l.RenewedAt = res.Group.ID, res.Credential.DeviceID, l.PairedAt
	for _, m := range res.Group.Members {
		if m.Machine == l.Target {
			l.Bases = clientBases(append(l.Bases, fleet.MemberBases(m)...))
		}
	}
	for _, d := range res.Group.Devices {
		if d.DeviceID == l.Device {
			l.Name = d.Name
		}
	}
}

// keepPair stores the token and the link.
func (c *cli) keepPair(ctx context.Context, l clientLink, token string) error {
	if err := os.MkdirAll(c.paths.Dir, 0o700); err != nil {
		return err
	}
	if err := c.clientSecrets().Set(ctx, l.Device, token); err != nil {
		return err
	}
	return c.saveClientLink(l)
}

// localDaemonAnswers is true when a daemon answers on the loopback port of this machine.
func (c *cli) localDaemonAnswers(ctx context.Context) bool {
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		return false
	}
	var info notify.DaemonInfo
	return getLocal(ctx, cfg, "/v1/whoami", &info)
}

// pairTarget reads whoami of the daemon at base and checks that it takes CLI clients.
func (c *cli) pairTarget(ctx context.Context, hc *http.Client, host, base string) (notify.DaemonInfo, error) {
	var info notify.DaemonInfo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/whoami", nil)
	if err != nil {
		return info, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return info, fmt.Errorf("No daemon answers at %s. Make sure that Tailscale is on and the daemon runs on %s.", strings.TrimPrefix(base, "http://"), host)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info) != nil || info.Machine == "" {
		return info, fmt.Errorf("The answer at %s is not of an oversire daemon.", strings.TrimPrefix(base, "http://"))
	}
	if !slices.Contains(info.Features, fleet.FeatureCLIClients) {
		return info, fmt.Errorf("oversire %s on %s does not take CLI clients. Update it on %s: oversire update", info.Version, host, host)
	}
	if info.Group == "" {
		return info, fmt.Errorf("%s has no group yet. Start the daemon on %s, then try again.", info.Machine, host)
	}
	return info, nil
}

// pairByRequest sends a join request and waits for the approval on the target.
func (c *cli) pairByRequest(ctx context.Context, hc *http.Client, host, base, target string, req fleet.JoinRequest) (fleet.JoinResult, error) {
	p, err := fleet.RequestJoin(ctx, peer.New(hc), base, req)
	if err != nil {
		return fleet.JoinResult{}, fmt.Errorf("%s did not take the request: %w", target, err)
	}
	fmt.Fprintf(c.out, "Request %s sent to %s. Confirm code: %s.\nApprove it on %s: Settings › Machines, or oversire group approve %s\n",
		p.Request, target, p.Confirm, host, p.Request)
	deadline := time.Now().Add(clientPollMax)
	for {
		res, status, err := fleet.PollJoin(ctx, peer.New(hc), base, p.Request, req.Nonce)
		switch {
		case err == nil && status == fleet.StatusApproved:
			return res, nil
		case err == nil && status == fleet.StatusDenied:
			return res, fmt.Errorf("%s denied the request.", target)
		case err == nil && status == fleet.StatusExpired:
			return res, errors.New("The request expired. Try again.")
		}
		if time.Now().After(deadline) {
			return res, errors.New("The request expired. Try again.")
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(clientPollEvery):
		}
	}
}

// clientStatusReport is the answer of `oversire client status --json`.
type clientStatusReport struct {
	Paired    bool       `json:"paired"`
	Target    string     `json:"target,omitempty"`
	Host      string     `json:"host,omitempty"`
	Bases     []string   `json:"bases,omitempty"`
	Device    string     `json:"device,omitempty"`
	Name      string     `json:"name,omitempty"`
	Group     string     `json:"group,omitempty"`
	PairedAt  *time.Time `json:"pairedAt,omitempty"`
	RenewedAt *time.Time `json:"renewedAt,omitempty"`
	Reachable bool       `json:"reachable"`
	Version   string     `json:"version,omitempty"` // the version of the target
	Valid     bool       `json:"credentialValid"`
	Error     string     `json:"error,omitempty"`
	Off       bool       `json:"off,omitempty"` // OVERSIRE_CLIENT=off
}

func (c *cli) clientStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("client status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New("usage: oversire client status [--json]")}
	}
	r := clientStatusReport{Off: strings.EqualFold(c.env("OVERSIRE_CLIENT"), "off")}
	l, token, ok, err := c.clientLink()
	if err != nil {
		r.Error = err.Error()
	}
	if ok {
		r.Paired, r.Target, r.Host, r.Bases, r.Device, r.Name, r.Group = true, l.Target, l.Host, l.Bases, l.Device, l.Name, l.Group
		r.PairedAt, r.RenewedAt = &l.PairedAt, &l.RenewedAt
		d := daemonClient{base: l.Bases[0], alts: l.Bases[1:], http: &http.Client{Timeout: 10 * time.Second}, token: token, target: l.Target, host: l.Host}
		var info notify.DaemonInfo
		if err := d.call(ctx, http.MethodGet, "/v1/whoami", nil, &info); err != nil {
			r.Error = err.Error()
		} else {
			r.Reachable, r.Version = true, info.Version
			if err := d.call(ctx, http.MethodGet, "/v1/health", nil, nil); err == nil {
				r.Valid = true
			} else {
				r.Error = err.Error()
			}
		}
	}
	if *asJSON {
		return c.printJSON(r)
	}
	if !r.Paired {
		if r.Error != "" {
			return errors.New(r.Error)
		}
		fmt.Fprintln(c.out, "This CLI is not paired. Pair it with a daemon of the group: oversire client pair <host>")
		return nil
	}
	yesNo := map[bool]string{true: "yes", false: "no"}
	fmt.Fprintf(c.out, "target:      %s (host %s)\n", r.Target, r.Host)
	fmt.Fprintf(c.out, "addresses:   %s\n", strings.Join(r.Bases, ", "))
	fmt.Fprintf(c.out, "device:      %s (%s)\n", r.Device, r.Name)
	fmt.Fprintf(c.out, "group:       %s\n", r.Group)
	fmt.Fprintf(c.out, "paired:      %s\n", r.PairedAt.Local().Format(time.DateTime))
	fmt.Fprintf(c.out, "renewed:     %s\n", r.RenewedAt.Local().Format(time.DateTime))
	fmt.Fprintf(c.out, "reachable:   %s\n", yesNo[r.Reachable])
	fmt.Fprintf(c.out, "credential:  %s\n", map[bool]string{true: "valid", false: "not valid"}[r.Valid])
	if r.Off {
		fmt.Fprintln(c.out, "OVERSIRE_CLIENT=off: the commands go to the local daemon.")
	}
	if r.Error != "" {
		fmt.Fprintf(c.out, "error:       %s\n", r.Error)
	}
	return nil
}

func (c *cli) clientUnpair(ctx context.Context) error {
	l, ok, err := c.loadClientLink()
	if err != nil {
		// A bad link file: forget it.
		_ = os.Remove(c.clientFile())
		fmt.Fprintln(c.out, "The link file was not valid. It is removed.")
		return nil
	}
	if !ok {
		fmt.Fprintln(c.out, "This CLI is not paired.")
		return nil
	}
	store := c.clientSecrets()
	token, _ := store.Get(ctx, l.Device)
	var leaveErr error
	if token == "" {
		leaveErr = errors.New("the credential is missing")
	} else {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		d := daemonClient{base: l.Bases[0], alts: l.Bases[1:], http: &http.Client{Timeout: 10 * time.Second}, token: token, target: l.Target, host: l.Host}
		leaveErr = d.call(cctx, http.MethodPost, "/v1/group/leave", struct{}{}, nil)
		cancel()
	}
	store.Delete(ctx, l.Device)
	if err := os.Remove(c.clientFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if leaveErr != nil {
		fmt.Fprintf(c.out, "This CLI forgot the link to %s, but %s did not revoke the device: %v\nRevoke it on %s: Settings › Machines, or oversire group remove %s\n",
			l.Target, l.Target, leaveErr, l.Target, l.Device)
		return nil
	}
	fmt.Fprintf(c.out, "Unpaired from %s. The device %s is revoked. The commands go to the local daemon again.\n", l.Target, l.Device)
	return nil
}
