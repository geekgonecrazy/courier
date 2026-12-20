package unsub

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/geekgonecrazy/courier/store"
)

func TestParseHeaders(t *testing.T) {
	info := ParseHeaders(
		[]string{`<mailto:unsub@example.com?subject=unsubscribe>, <https://example.com/u?id=1>`},
		[]string{`List-Unsubscribe=One-Click`},
		[]string{`Example News <News.Example.COM>`},
	)
	if len(info.URIs) != 2 || info.URIs[0] != "mailto:unsub@example.com?subject=unsubscribe" || info.URIs[1] != "https://example.com/u?id=1" {
		t.Fatalf("uris = %v", info.URIs)
	}
	if !info.OneClick || info.ListID != "news.example.com" {
		t.Fatalf("info = %+v, want one-click with normalized list id", info)
	}
	if !info.HasUnsubscribe() {
		t.Fatal("HasUnsubscribe = false")
	}

	// One-click requires a valid HTTPS URI, and only trusted schemes survive.
	cases := []struct {
		name     string
		list     []string
		post     []string
		wantURIs []string
		oneClick bool
	}{
		{"no post", []string{"<https://example.com/u>"}, nil, []string{"https://example.com/u"}, false},
		{"post value differs", []string{"<https://example.com/u>"}, []string{"List-Unsubscribe=Yes"}, []string{"https://example.com/u"}, false},
		{"case-insensitive post", []string{"<https://example.com/u>"}, []string{"list-unsubscribe=one-click"}, []string{"https://example.com/u"}, true},
		{"http only is not one-click", []string{"<http://example.com/u>"}, []string{"List-Unsubscribe=One-Click"}, []string{"http://example.com/u"}, false},
		{"unsupported scheme dropped", []string{"<javascript:alert(1)>, <ftp://example.com/u>"}, nil, nil, false},
		{"bare URI accepted", []string{"https://example.com/u"}, nil, []string{"https://example.com/u"}, false},
		{"duplicates dropped", []string{"<https://example.com/u>, <https://example.com/u>"}, nil, []string{"https://example.com/u"}, false},
		{"missing host dropped", []string{"<https:///path>"}, nil, nil, false},
	}
	for _, tc := range cases {
		got := ParseHeaders(tc.list, tc.post, nil)
		if !reflect.DeepEqual(got.URIs, tc.wantURIs) || got.OneClick != tc.oneClick {
			t.Errorf("%s: got uris=%v oneClick=%v, want %v %v", tc.name, got.URIs, got.OneClick, tc.wantURIs, tc.oneClick)
		}
	}

	// Multiple List-Unsubscribe header lines are combined.
	multi := ParseHeaders([]string{"<https://example.com/a>", "<mailto:u@example.com>"}, nil, nil)
	if len(multi.URIs) != 2 {
		t.Fatalf("multiple headers uris = %v", multi.URIs)
	}
}

func TestParseListID(t *testing.T) {
	cases := map[string]string{
		`News <List.Example.com>`: "list.example.com",
		`<list.example.com>`:      "list.example.com",
		`list.example.com`:        "list.example.com",
		`  `:                      "",
	}
	for in, want := range cases {
		if got := ParseListID([]string{in}); got != want {
			t.Errorf("ParseListID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChoose(t *testing.T) {
	oneClick := store.MailUnsubscribeInfo{
		URIs:     []string{"mailto:u@example.com", "http://example.com/u", "https://example.com/u"},
		OneClick: true,
	}
	plan, ok := Choose(oneClick)
	if !ok || plan.Method != MethodOneClick || plan.Target != "https://example.com/u" {
		t.Fatalf("one-click plan = %+v %v", plan, ok)
	}
	plain := store.MailUnsubscribeInfo{URIs: []string{"mailto:u@example.com", "http://example.com/u"}}
	plan, ok = Choose(plain)
	if !ok || plan.Method != MethodHTTP || plan.Target != "http://example.com/u" {
		t.Fatalf("http plan = %+v %v", plan, ok)
	}
	mailtoOnly := store.MailUnsubscribeInfo{URIs: []string{"mailto:u@example.com"}}
	plan, ok = Choose(mailtoOnly)
	if !ok || plan.Method != MethodMailto || plan.Target != "mailto:u@example.com" {
		t.Fatalf("mailto plan = %+v %v", plan, ok)
	}
	if _, ok := Choose(store.MailUnsubscribeInfo{}); ok {
		t.Fatal("empty info yielded a plan")
	}
}

func TestParseMailto(t *testing.T) {
	m, err := ParseMailto("mailto:unsub@example.com?subject=Please%20remove&body=bye%0Athere")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.To, []string{"unsub@example.com"}) || m.Subject != "Please remove" || m.Body != "bye\nthere" {
		t.Fatalf("mailto = %+v", m)
	}
	// Defaults when no query is present; multiple recipients supported.
	m, err = ParseMailto("mailto:a@example.com,b@example.com")
	if err != nil || len(m.To) != 2 || m.Subject != "unsubscribe" || !strings.Contains(m.Body, "unsubscribe") {
		t.Fatalf("default mailto = %+v (%v)", m, err)
	}
	for _, bad := range []string{"https://example.com/u", "mailto:", "mailto:not an address"} {
		if _, err := ParseMailto(bad); err == nil {
			t.Errorf("ParseMailto(%q) succeeded, want error", bad)
		}
	}
	if _, err := ParseMailto("mailto:a@example.com?subject=hi%0ABcc:%20x@example.com"); err == nil {
		t.Error("line break in mailto subject accepted")
	}
}

func TestPerformHTTP(t *testing.T) {
	var (
		mu     sync.Mutex
		reqs   []*http.Request
		bodies []string
		status = http.StatusOK
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, r.Clone(r.Context()))
		bodies = append(bodies, string(b))
		st := status
		mu.Unlock()
		w.WriteHeader(st)
	}))
	defer srv.Close()
	client := srv.Client()

	if err := PerformHTTP(context.Background(), client, Plan{Method: MethodOneClick, Target: srv.URL + "/one-click"}); err != nil {
		t.Fatalf("one-click: %v", err)
	}
	if err := PerformHTTP(context.Background(), client, Plan{Method: MethodHTTP, Target: srv.URL + "/get"}); err != nil {
		t.Fatalf("http get: %v", err)
	}
	mu.Lock()
	gotReqs := append([]*http.Request(nil), reqs...)
	gotBodies := append([]string(nil), bodies...)
	mu.Unlock()
	if len(gotReqs) != 2 || gotReqs[0].Method != http.MethodPost || gotBodies[0] != OneClickBody ||
		gotReqs[0].Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("one-click request = method %q body %q headers %v", gotReqs[0].Method, gotBodies[0], gotReqs[0].Header)
	}
	if gotReqs[1].Method != http.MethodGet || gotBodies[1] != "" {
		t.Fatalf("get request = method %q body %q", gotReqs[1].Method, gotBodies[1])
	}

	// A non-2xx response is a failure.
	mu.Lock()
	status = http.StatusNotFound
	mu.Unlock()
	if err := PerformHTTP(context.Background(), client, Plan{Method: MethodHTTP, Target: srv.URL + "/missing"}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404 error = %v", err)
	}
	if err := PerformHTTP(context.Background(), client, Plan{Method: MethodMailto, Target: "mailto:x@example.com"}); err == nil {
		t.Fatal("mailto accepted by HTTP performer")
	}
}

func TestSafeHTTPClientBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	err := PerformHTTP(context.Background(), NewHTTPClient(), Plan{Method: MethodHTTP, Target: srv.URL})
	if err == nil {
		t.Fatal("safe client reached a loopback unsubscribe endpoint")
	}
}

func TestIsPublicIP(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1":            false,
		"10.0.0.1":             false,
		"172.16.0.1":           false,
		"192.168.1.1":          false,
		"169.254.169.254":      false,
		"100.64.0.1":           false,
		"0.0.0.0":              false,
		"224.0.0.1":            false,
		"::1":                  false,
		"fc00::1":              false,
		"fe80::1":              false,
		"2001:db8::1":          false,
		"8.8.8.8":              true,
		"93.184.216.34":        true,
		"2606:4700:4700::1111": true,
	}
	for raw, want := range cases {
		if got := isPublicIP(net.ParseIP(raw)); got != want {
			t.Errorf("isPublicIP(%s) = %v, want %v", raw, got, want)
		}
	}
	if isPublicIP(nil) {
		t.Error("nil IP considered public")
	}
}
