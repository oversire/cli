package zaiquota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The answer of 2026-12-20 for a Max plan, with a weekly window from an older answer.
const maxAnswer = `{"code":200,"msg":"Operation successful","success":true,"data":{"level":"max","limits":[
{"type":"TIME_LIMIT","unit":5,"number":1,"usage":4000,"currentValue":146,"remaining":3854,"percentage":3,"nextResetTime":1798224967998,
 "usageDetails":[{"modelCode":"search-prime","usage":88}]},
{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":30,"nextResetTime":1797827027657},
{"type":"TOKENS_LIMIT","unit":6,"number":1,"percentage":12},
{"type":"OTHER","unit":3,"number":1,"percentage":99}]}}`

func serve(t *testing.T, status int, body string) (*httptest.Server, *string) {
	t.Helper()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != quotaPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &auth
}

func TestReadMapsTheWindows(t *testing.T) {
	srv, auth := serve(t, http.StatusOK, maxAnswer)
	a, err := New(srv.Client()).Read(context.Background(), srv.URL, "k.secret")
	if err != nil {
		t.Fatal(err)
	}
	if *auth != "k.secret" {
		t.Fatalf("Authorization = %q, want the raw key", *auth)
	}
	if a.Plan != "GLM Coding Max" || a.Limits == nil || a.Limits.Plan != a.Plan || a.ID != "" {
		t.Fatalf("account = %+v", a)
	}
	ws := a.Limits.Windows
	if len(ws) != 3 {
		t.Fatalf("windows = %+v", ws)
	}
	mcp, five, week := ws[0], ws[1], ws[2]
	if mcp.Key != "monthly" || mcp.Scope != "mcp" || mcp.Minutes != 43200 || mcp.UsedPercent != 3.65 ||
		!mcp.ResetsAt.Equal(time.UnixMilli(1798224967998)) {
		t.Fatalf("mcp = %+v", mcp)
	}
	if five.Key != "five_hour" || five.Scope != "" || five.Minutes != 300 || five.UsedPercent != 30 ||
		!five.ResetsAt.Equal(time.UnixMilli(1797827027657)) {
		t.Fatalf("five_hour = %+v", five)
	}
	if week.Key != "weekly" || week.UsedPercent != 12 || !week.ResetsAt.IsZero() {
		t.Fatalf("weekly = %+v", week)
	}
}

func TestReadErrorsHoldNoKey(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusUnauthorized, `{}`, "refused the key"},
		{http.StatusInternalServerError, `{}`, "HTTP 500"},
		{http.StatusOK, `not json`, "not valid"},
		{http.StatusOK, `{"code":1001,"msg":"k.secret bad","success":false}`, "code 1001"},
	} {
		srv, _ := serve(t, tc.status, tc.body)
		_, err := New(srv.Client()).Read(context.Background(), srv.URL, "k.secret")
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "k.secret") {
			t.Fatalf("status %d: err = %v", tc.status, err)
		}
	}
	if _, err := New(nil).Read(context.Background(), "http://127.0.0.1:1", ""); err == nil {
		t.Fatal("an empty key must fail")
	}
}

func TestOrigin(t *testing.T) {
	for _, tc := range []struct {
		provider, base, want string
		ok                   bool
	}{
		{"zai", "https://api.z.ai/api/anthropic", originGlobal, true},
		{"custom", "https://open.bigmodel.cn/api/anthropic", originChina, true},
		{"zai", "https://proxy.example.com", "", false},
		{"zai", "", originGlobal, true},
		{"zai-coding-plan", "", originGlobal, true},
		{"zhipuai-coding-plan", "", originChina, true},
		{"anthropic", "", "", false},
	} {
		got, ok := Origin(tc.provider, tc.base)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Origin(%q, %q) = %q, %v", tc.provider, tc.base, got, ok)
		}
	}
}

func TestQuotaSkipsOtherVendors(t *testing.T) {
	_, ok, err := New(nil).Quota(context.Background(), "anthropic", "", "k")
	if ok || err != nil {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
}
