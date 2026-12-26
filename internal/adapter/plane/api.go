package plane

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	attemptTimeout = 30 * time.Second
	maxBody        = 64 << 20
	maxText        = 160
)

type api struct {
	host, web, workspace, token string
	http                        HTTP // through the gate
	plain                       HTTP // no key and no gate, for storage
	log                         *slog.Logger
}

func (a *api) v1() string { return "/api/v1/workspaces/" + a.workspace }
func (a *api) v2() string { return "/api/v2/workspaces/" + a.workspace }

func (a *api) projectWeb(project string) string {
	return a.web + "/" + a.workspace + "/projects/" + project
}

func (a *api) itemURL(key string) string { return a.web + "/" + a.workspace + "/browse/" + key + "/" }

// timeout limits one attempt, with the read of the body. It is below the gate, so a wait there does not count.
type timeout struct{ base HTTP }

func (t timeout) Do(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), attemptTimeout)
	resp, err := t.base.Do(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = canceled{resp.Body, cancel}
	return resp, nil
}

type canceled struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c canceled) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close()
}

// send makes one call. out can be nil.
func (a *api) send(ctx context.Context, method, path string, query url.Values, body, out any) error {
	req, err := a.request(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		var known *vendors.Error // the block of the gate
		if errors.As(err, &known) {
			return err
		}
		return vendors.Transport(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return a.answer(req, resp, out)
}

func (a *api) request(ctx context.Context, method, path string, query url.Values, body any) (*http.Request, error) {
	address := a.host + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, payload)
	if err != nil {
		return nil, vendors.Transport(err)
	}
	req.Header.Set("X-Api-Key", a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "oversire")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// answer reads the answer of req into out.
func (a *api) answer(req *http.Request, resp *http.Response, out any) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		to, err := req.URL.Parse(resp.Header.Get("Location"))
		if err != nil {
			to = &url.URL{}
		}
		return vendors.Vendor(strconv.Itoa(resp.StatusCode), "Plane moved to "+to.Scheme+"://"+to.Host+". Set it as the host.")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return vendors.Transport(err)
	}
	if resp.StatusCode >= 300 {
		return a.failure(resp, data)
	}
	if len(data) > maxBody {
		return vendors.Decoding("the answer of Plane is too large")
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return vendors.Decoding("the answer of Plane has a wrong form")
	}
	return nil
}

func (a *api) failure(resp *http.Response, data []byte) error {
	var body struct {
		Code    any `json:"error_code"`
		Detail  any `json:"detail"`
		Error   any `json:"error"`
		Message any `json:"message"`
	}
	_ = json.Unmarshal(data, &body) // an HTML page has no text for the user
	str := func(v any) string { s, _ := v.(string); return s }
	if resp.StatusCode == http.StatusNotFound && str(body.Code) == vendors.CodePendingIntake {
		return vendors.Vendor(vendors.CodePendingIntake, a.clean(cmp.Or(str(body.Error), "The item is pending in the intake")))
	}
	message := "Plane gave HTTP " + strconv.Itoa(resp.StatusCode)
	if text := cmp.Or(str(body.Detail), str(body.Error), str(body.Message)); text != "" {
		message = "Plane: " + a.clean(text)
	}
	return vendors.StatusError(resp.StatusCode, vendors.RetryAfter(resp.Header.Get("Retry-After")), message)
}

// clean removes the token and cuts the text.
func (a *api) clean(text string) string {
	if a.token != "" {
		text = strings.ReplaceAll(text, a.token, "***")
	}
	if r := []rune(text); len(r) > maxText {
		return string(r[:maxText])
	}
	return text
}

// row is one entry of a list. Its id is that of the row, else the field that names it.
type row struct {
	id   ref
	data json.RawMessage
}

// rows collects the pages of one list, each id one time.
type rows struct {
	list []row
	seen map[ref]bool
}

// add gives the number of new rows. A row with no id is left out.
func (r *rows) add(page []json.RawMessage) (int, error) {
	if r.seen == nil {
		r.seen = map[ref]bool{}
	}
	before := len(r.list)
	for _, data := range page {
		var key struct {
			ID     ref `json:"id"`
			Issue  ref `json:"issue"`
			Member ref `json:"member"`
		}
		if json.Unmarshal(data, &key) != nil {
			return 0, vendors.Decoding("a row of a Plane list has a wrong form")
		}
		id := cmp.Or(key.ID, key.Issue, key.Member)
		if id != "" && !r.seen[id] {
			r.seen[id] = true
			r.list = append(r.list, row{id, data})
		}
	}
	return len(r.list) - before, nil
}

// decodeRows reads each row as a T.
func decodeRows[T any](list []row) ([]T, error) {
	out := make([]T, len(list))
	for i, r := range list {
		if json.Unmarshal(r.data, &out[i]) != nil {
			return nil, vendors.Decoding("a row of a Plane list has a wrong type")
		}
	}
	return out, nil
}

const uploadTimeout = 2 * time.Minute

// upload sends a file to the storage form of an attachment. The address is signed, so no error holds it.
func (a *api) upload(ctx context.Context, address string, fields map[string]any, f source.Upload) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if value, ok := fields[key].(string); ok {
			if err := form.WriteField(key, value); err != nil {
				return err
			}
		}
	}
	// The file is the last part: storage ignores each field after it.
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition("file", f.Name)}, "Content-Type": {f.MimeType},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(f.Data); err != nil {
		return err
	}
	if err := form.Close(); err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, uploadTimeout)
	defer cancel()
	silent := &vendors.Error{Kind: vendors.ErrTransport, Message: "Storage gave no answer for " + f.Name}
	req, err := http.NewRequestWithContext(limited, http.MethodPost, address, &body)
	if err != nil {
		return silent
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp, err := a.plain.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return silent
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		status := strconv.Itoa(resp.StatusCode)
		return vendors.Vendor(status, "Storage gave HTTP "+status+" for "+f.Name)
	}
	return nil
}

// page is one answer of a list: a plain array, {results} of v1 or {data} of v2.
type page struct {
	Results    []json.RawMessage `json:"results"`
	Data       []json.RawMessage `json:"data"`
	More       bool              `json:"next_page_results"`
	NextCursor string            `json:"next_cursor"`
	Next       json.RawMessage   `json:"next"`
	plain      bool
}

func (p *page) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		p.plain = true
		return json.Unmarshal(b, &p.Results)
	}
	type body page
	if err := json.Unmarshal(b, (*body)(p)); err != nil {
		return err
	}
	if p.Results == nil {
		p.Results = p.Data
	}
	return nil
}

func (a *api) page(ctx context.Context, path string, query url.Values) (page, error) {
	var p page
	if err := a.send(ctx, http.MethodGet, path, query, nil, &p); err != nil {
		return page{}, err
	}
	if p.Results == nil {
		return page{}, vendors.Decoding("the answer of Plane has no list")
	}
	return p, nil
}

// capped cuts the list at max and writes a warning when rows are left.
func (a *api) capped(list []row, max int, more bool, path string) []row {
	if more || len(list) > max {
		a.log.Warn("the Plane list has more rows than OverSire reads", "path", path, "max", max)
	}
	return list[:min(len(list), max)]
}

// list follows the cursor of a v1 list up to max rows, or until all wanted rows are there.
func (a *api) list(ctx context.Context, path string, query url.Values, max int, until func([]row) bool) ([]row, error) {
	q := clone(query)
	// The cursor holds the page number, so the page size must not change between pages.
	q.Set("per_page", strconv.Itoa(min(100, max)))
	var out rows
	for {
		p, err := a.page(ctx, path, q)
		if err != nil {
			return nil, err
		}
		if _, err := out.add(p.Results); err != nil {
			return nil, err
		}
		more := !p.plain && p.More && p.NextCursor != "" && p.NextCursor != q.Get("cursor")
		switch {
		case len(out.list) >= max:
			return a.capped(out.list, max, more, path), nil
		case !more || until != nil && until(out.list):
			return out.list, nil
		}
		q.Set("cursor", p.NextCursor)
	}
}

// listOffset follows the offset of a v2 list up to max rows.
func (a *api) listOffset(ctx context.Context, path string, query url.Values, size, max int) ([]row, error) {
	size = min(size, max)
	q := clone(query)
	q.Set("per_page", strconv.Itoa(size))
	var out rows
	for offset := 0; ; {
		q.Set("offset", strconv.Itoa(offset))
		p, err := a.page(ctx, path, q)
		if err != nil {
			return nil, err
		}
		added, err := out.add(p.Results)
		if err != nil {
			return nil, err
		}
		offset += len(p.Results)
		more := !p.plain && len(p.Results) >= size && string(p.Next) != "null" && added > 0
		switch {
		case len(out.list) >= max:
			return a.capped(out.list, max, more, path), nil
		case !more:
			return out.list, nil
		}
	}
}

func clone(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = v
	}
	return out
}
