package providertest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Answers gives fixed answers by "METHOD url". The answers of one key play in order; the last one repeats.
type Answers struct {
	mu       sync.Mutex
	answers  map[string][]Answer
	requests []*http.Request
}

type Answer struct {
	Status int // 0: 200
	Header http.Header
	Body   string
}

func NewAnswers() *Answers { return &Answers{answers: map[string][]Answer{}} }

func (a *Answers) On(method, url string, as ...Answer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[method+" "+url] = as
}

func (a *Answers) Do(req *http.Request) (*http.Response, error) {
	kept := req.Clone(req.Context())
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		kept.Body = io.NopCloser(bytes.NewReader(body))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = append(a.requests, kept)
	key := req.Method + " " + req.URL.String()
	list := a.answers[key]
	if len(list) == 0 {
		return nil, errors.New("no answer for " + key)
	}
	if len(list) > 1 {
		a.answers[key] = list[1:]
	}
	status := list[0].Status
	if status == 0 {
		status = http.StatusOK
	}
	h := list[0].Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(list[0].Body)), Request: req}, nil
}

// Requests gives the requests in order, each with its body.
func (a *Answers) Requests() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// ExitError is the error of a Runner for an exit that is not 0.
type ExitError int

func (e ExitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (e ExitError) ExitCode() int { return int(e) }
