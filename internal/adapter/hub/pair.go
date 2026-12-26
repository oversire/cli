package hub

import (
	"context"
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/vendors"
)

// Pair posts a pairing code to POST <hub>/pair. The answer holds the token of the new device.
func Pair(ctx context.Context, hub, code, name string) (vendors.PairResult, error) {
	var res vendors.PairResult
	err := (&API{Hub: hub, HTTP: http.DefaultClient}).Do(ctx, http.MethodPost, "/pair", map[string]string{"code": code, "name": name}, &res)
	if e, ok := errors.AsType[*StatusError](err); ok {
		switch e.Code {
		case http.StatusBadRequest:
			return res, errors.New("The code is not valid. A code has 8 letters and digits, for example ABCD-1234.") //nolint:staticcheck // a person reads the text
		case http.StatusUnauthorized:
			return res, errors.New("The code is unknown or old. Make a new runner code in the console.") //nolint:staticcheck // a person reads the text
		}
	}
	return res, err
}
