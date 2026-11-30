package litellm

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

type accessProxy struct {
	baseURL  string
	localKey string
	listener net.Listener
	server   *http.Server
}

func newAccessProxy(
	target *url.URL, transport *http.Transport, apiKey, accessID, accessSecret string,
) (*accessProxy, error) {
	if target == nil || transport == nil {
		return nil, errors.New("access proxy requires a target and transport")
	}
	destination := *target
	localKey := rand.Text()
	reverse := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{
				Path:       pr.In.URL.Path,
				RawPath:    pr.In.URL.RawPath,
				ForceQuery: pr.In.URL.ForceQuery,
			}
			pr.SetURL(&destination)
			pr.Out.Host = destination.Host
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			stripAccessProxyHeaders(pr.Out.Header)
			stripAccessProxyHeaders(pr.Out.Trailer)
			pr.Out.Header.Set("X-Api-Key", apiKey)
			pr.Out.Header.Set("CF-Access-Client-Id", accessID)
			pr.Out.Header.Set("CF-Access-Client-Secret", accessSecret)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusSwitchingProtocols || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
				return errors.New("unsupported upstream response")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		},
	}

	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    32 << 10,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			keys := r.Header.Values("X-Api-Key")
			if len(keys) != 1 || subtle.ConstantTimeCompare([]byte(keys[0]), []byte(localKey)) != 1 {
				http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
				return
			}
			if accessProxyUpgradeRequested(r.Header) {
				http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
				return
			}
			reverse.ServeHTTP(w, r)
		}),
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		_ = server.Serve(listener)
	}()
	return &accessProxy{
		baseURL:  "http://" + listener.Addr().String(),
		localKey: localKey,
		listener: listener,
		server:   server,
	}, nil
}

func (p *accessProxy) Close() {
	_ = p.server.Close()
	_ = p.listener.Close()
}

func stripAccessProxyHeaders(headers http.Header) {
	for name := range headers {
		lower := strings.ToLower(name)
		switch lower {
		case "authorization", "proxy-authorization", "cookie", "x-api-key", "forwarded", "x-real-ip":
			delete(headers, name)
		default:
			if strings.HasPrefix(lower, "cf-access-") || strings.HasPrefix(lower, "x-forwarded-") {
				delete(headers, name)
			}
		}
	}
}

func accessProxyUpgradeRequested(headers http.Header) bool {
	if len(headers.Values("Upgrade")) > 0 {
		return true
	}
	for _, line := range headers.Values("Connection") {
		for token := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}
