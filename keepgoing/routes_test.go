package keepgoing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func serve(t *testing.T, r *rig, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	for _, rt := range r.d.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestHoldRoute(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	w := serve(t, r, http.MethodPost, "/v1/questions/turn:s1:1/hold", "")
	var p wire.KeepGoingPlan
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.State != wire.KeepGoingHeld {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := serve(t, r, http.MethodPost, "/v1/questions/turn:s1:9/hold", ""); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestKeepGoingRoute(t *testing.T) {
	r := newRig(t)
	w := serve(t, r, http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":false}`)
	var a wire.SessionAuto
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &a) != nil || a.KeepGoing || !r.sw.Off("s1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = serve(t, r, http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":true}`)
	if w.Code != http.StatusOK || r.sw.Off("s1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := serve(t, r, http.MethodPut, "/v1/sessions/none/keep-going", `{"on":true}`); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := serve(t, r, http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":`); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
