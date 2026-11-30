package litellm

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccessProxy(t *testing.T) {
	const (
		apiKey       = "fake-provider-key"
		accessID     = "fake-access-id"
		accessSecret = "fake-access-secret"
	)
	var originCalls, redirectCalls atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer redirectTarget.Close()

	spoofedHeaders := []string{
		"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"X-Forwarded-Port", "X-Real-Ip", "Authorization", "Proxy-Authorization",
		"Cookie", "Cf-Access-Jwt-Assertion", "Cf-Access-Token",
	}
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		switch r.URL.Path {
		case "/prefix/redirect":
			http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
		case "/prefix/switch":
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "websocket")
			w.WriteHeader(http.StatusSwitchingProtocols)
		case "/prefix/team/list":
			if got := r.URL.RequestURI(); got != "/prefix/team/list?user_id=a%2Bb" {
				t.Error("origin did not receive the expected request URI")
			}
			if r.Method != http.MethodPost {
				t.Error("origin did not receive POST")
			}
			if r.Host != r.Context().Value(http.LocalAddrContextKey).(net.Addr).String() {
				t.Error("origin did not receive its own authority")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != `{"sample":true}` {
				t.Error("origin did not receive the expected body")
			}
			for name, want := range map[string]string{
				"X-Api-Key": apiKey, "Cf-Access-Client-Id": accessID, "Cf-Access-Client-Secret": accessSecret,
			} {
				if !slices.Equal(r.Header.Values(name), []string{want}) {
					t.Errorf("origin did not receive exactly the configured %s", name)
				}
			}
			for _, name := range spoofedHeaders {
				if len(r.Header.Values(name)) != 0 {
					t.Errorf("origin received unexpected %s", name)
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, "ok")
		case "/prefix/query":
			if got := r.URL.RequestURI(); got != "/prefix/query?first=x;y&second=%2b" {
				t.Error("origin did not receive the verbatim query")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("origin received an unexpected path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	origin.Config.ErrorLog = log.New(io.Discard, "", 0)
	origin.StartTLS()
	defer origin.Close()

	target, err := url.Parse(origin.URL + "/prefix")
	if err != nil {
		t.Fatal("could not parse test origin URL")
	}
	proxy, err := newAccessProxy(target, origin.Client().Transport.(*http.Transport), apiKey, accessID, accessSecret)
	if err != nil {
		t.Fatal("could not start test proxy")
	}
	defer proxy.Close()
	if proxy.localKey == "" || proxy.localKey == apiKey || proxy.localKey == accessID || proxy.localKey == accessSecret {
		t.Fatal("proxy did not create an independent local key")
	}

	localTransport := &http.Transport{}
	defer localTransport.CloseIdleConnections()
	client := &http.Client{Timeout: 10 * time.Second, Transport: localTransport}
	send := func(t *testing.T, baseURL, path string, keys []string, headers http.Header) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(`{"sample":true}`))
		if err != nil {
			t.Fatal("could not create request")
		}
		req.Host = "untrusted.invalid"
		for name, values := range headers {
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
		for _, key := range keys {
			req.Header.Add("X-Api-Key", key)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("request to local proxy failed")
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal("could not read proxy response")
		}
		return resp.StatusCode, resp.Header, string(body)
	}
	requireBadGateway := func(t *testing.T, status int, headers http.Header, body string) {
		t.Helper()
		if status != http.StatusBadGateway || len(headers.Values("Location")) != 0 || body != "Bad Gateway\n" {
			t.Errorf("expected a generic 502 with no Location, got status %d", status)
		}
	}
	const teamPath = "/team/list?user_id=a%2Bb"
	validKeys := []string{proxy.localKey}

	for _, tt := range []struct {
		name string
		keys []string
	}{
		{"missing key", nil},
		{"wrong key", []string{"fake-wrong-key"}},
		{"duplicate keys", []string{proxy.localKey, proxy.localKey}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, _, _ := send(t, proxy.baseURL, teamPath, tt.keys, nil)
			if status != http.StatusUnauthorized || originCalls.Load() != 0 {
				t.Errorf("expected local rejection without contacting origin, got status %d", status)
			}
		})
	}
	t.Run("header size is bounded", func(t *testing.T) {
		status, _, _ := send(t, proxy.baseURL, teamPath, validKeys, http.Header{
			"X-Sample": {strings.Repeat("x", 128<<10)},
		})
		if status != http.StatusRequestHeaderFieldsTooLarge || originCalls.Load() != 0 {
			t.Errorf("expected oversized header rejection before origin, got status %d", status)
		}
	})
	t.Run("upgrade blocked before forwarding", func(t *testing.T) {
		status, _, _ := send(t, proxy.baseURL, teamPath, validKeys, http.Header{
			"Connection": {"keep-alive", "UpGrAdE"},
			"Upgrade":    {"websocket"},
		})
		if status != http.StatusBadRequest || originCalls.Load() != 0 {
			t.Errorf("expected local upgrade rejection without contacting origin, got status %d", status)
		}
	})
	t.Run("forwards configured credentials and request", func(t *testing.T) {
		headers := http.Header{
			"Cf-Access-Client-Id":     {"fake-spoof-id", "fake-other-id"},
			"Cf-Access-Client-Secret": {"fake-spoof-secret"},
		}
		for _, name := range spoofedHeaders {
			headers.Set(name, "fake-spoofed-value")
		}
		status, _, body := send(t, proxy.baseURL, teamPath, validKeys, headers)
		if status != http.StatusCreated || body != "ok" || originCalls.Load() != 1 {
			t.Errorf("expected origin response after exactly one call, got status %d", status)
		}
	})
	t.Run("verbatim query", func(t *testing.T) {
		status, _, _ := send(t, proxy.baseURL, "/query?first=x;y&second=%2b", validKeys, nil)
		if status != http.StatusNoContent {
			t.Errorf("expected query to reach origin, got status %d", status)
		}
	})
	t.Run("redirect blocked", func(t *testing.T) {
		status, headers, body := send(t, proxy.baseURL, "/redirect", validKeys, nil)
		requireBadGateway(t, status, headers, body)
		if redirectCalls.Load() != 0 {
			t.Error("proxy leaked a redirect to a second origin")
		}
	})
	t.Run("upstream switch blocked", func(t *testing.T) {
		status, headers, body := send(t, proxy.baseURL, "/switch", validKeys, nil)
		requireBadGateway(t, status, headers, body)
	})
	t.Run("untrusted TLS fails", func(t *testing.T) {
		transport := &http.Transport{}
		defer transport.CloseIdleConnections()
		untrusted, err := newAccessProxy(target, transport, apiKey, accessID, accessSecret)
		if err != nil {
			t.Fatal("could not start untrusted TLS test proxy")
		}
		defer untrusted.Close()
		before := originCalls.Load()
		status, headers, body := send(t, untrusted.baseURL, teamPath, []string{untrusted.localKey}, nil)
		requireBadGateway(t, status, headers, body)
		if originCalls.Load() != before {
			t.Error("untrusted TLS connection reached the origin handler")
		}
	})
	t.Run("close stops serving", func(t *testing.T) {
		proxy.Close()
		resp, err := client.Get(proxy.baseURL)
		if err == nil {
			resp.Body.Close()
			t.Error("proxy still accepts connections after Close")
		}
	})
}
