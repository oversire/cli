package fleet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// RecordTaker copies the home store of the old home. It implements HomeTaker.
type RecordTaker struct {
	log    *Records
	remote Remote
	logger *slog.Logger
}

// NewRecordTaker makes the taker of log.
func NewRecordTaker(log *Records, remote Remote, logger *slog.Logger) *RecordTaker {
	if logger == nil {
		logger = slog.Default()
	}
	return &RecordTaker{log: log, remote: remote, logger: logger}
}

// TakeHome copies all records of the old home at base (GET /v1/store/ops from 0 until more is false) with their HLC.
// When the old home does not answer, offline is true and the move goes on: the apps then push their full local store.
func (t *RecordTaker) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	after := 0
	for {
		var page StorePull
		limited, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := exchange(limited, t.remote, methodGet, fmt.Sprintf("%s/v1/store/ops?after=%d&limit=%d", base, after, StorePageLimit), token, nil, &page)
		cancel()
		if errors.Is(err, ErrDown) && after == 0 {
			t.logger.WarnContext(ctx, "store: the old home does not answer; the apps push their stores", "home", base, "err", err)
			return 0, true, nil
		}
		if err != nil {
			return records, false, fmt.Errorf("store: the old home: %w", err)
		}
		for i, op := range page.Ops {
			if err := t.log.check(op, fmt.Sprintf("ops[%d]", i)); err != nil {
				return records, false, fmt.Errorf("store: the old home sent a bad op: %w", err)
			}
		}
		if _, err := t.log.Apply(page.Ops); err != nil {
			return records, false, err
		}
		records += len(page.Ops)
		if !page.More || page.Cursor <= after {
			return records, false, nil
		}
		after = page.Cursor
	}
}

// answerError is an answer of a store API that is not 2xx. Its text has the status line.
type answerError struct{ *RemoteError }

func (e answerError) Error() string { return "answered " + e.Status + ": " + e.Text }

func (e answerError) Unwrap() error { return e.RemoteError }

// exchange sends one request to a store API, of an old home or of the cloud hub.
func exchange(ctx context.Context, remote Remote, method, url, token string, in, out any) error {
	err := remote.Do(ctx, method, url, token, in, out)
	if re, ok := errors.AsType[*RemoteError](err); ok {
		if token != "" {
			re.Text = strings.ReplaceAll(re.Text, token, "[token]")
		}
		return answerError{re}
	}
	return err
}
