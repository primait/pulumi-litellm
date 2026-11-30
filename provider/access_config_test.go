package litellm

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	upstream "github.com/BerriAI/terraform-provider-litellm/litellm"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func TestAccessConfigure(t *testing.T) {
	const (
		apiKey       = "fixture-api-key"
		accessID     = "fixture-access-id"
		accessSecret = "fixture-access-secret"
		httpsBase    = "https://example.test"
	)
	t.Run("validation", func(t *testing.T) {
		for _, tc := range []struct {
			name, base, id, secret string
			insecure, valid        bool
		}{
			{"disabled", "http://example.test", "", "", true, true},
			{"missing ID", httpsBase, "", accessSecret, false, false},
			{"missing secret", httpsBase, accessID, "", false, false},
			{"HTTP", "http://example.test", accessID, accessSecret, false, false},
			{"no host", "https:///prefix", accessID, accessSecret, false, false},
			{"relative", "/prefix", accessID, accessSecret, false, false},
			{"malformed", "https://example.test/%" + accessSecret, accessID, accessSecret, false, false},
			{"invalid port", "https://example.test:65536", accessID, accessSecret, false, false},
			{"userinfo", "https://" + accessID + ":" + accessSecret + "@example.test", accessID, accessSecret, false, false},
			{"query", "https://example.test/?" + apiKey, accessID, accessSecret, false, false},
			{"empty query", "https://example.test/?", accessID, accessSecret, false, false},
			{"fragment", "https://example.test/#" + accessSecret, accessID, accessSecret, false, false},
			{"empty fragment", "https://example.test/#", accessID, accessSecret, false, false},
			{"insecure", httpsBase, accessID, accessSecret, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := upstream.Provider()
				started := false
				wrapAccessConfigure(p, func(*url.URL, *http.Transport, string, string, string) (*accessProxy, error) {
					started = true
					return nil, errors.New("unexpected proxy start")
				})
				meta, err := configureAccessTestProvider(p, accessConfigData(t, p, tc.base, apiKey, tc.id, tc.secret, tc.insecure))
				if started {
					t.Fatal("proxy starter was called")
				}
				if (err == nil) != tc.valid {
					t.Fatal("unexpected configuration result")
				}
				if err != nil {
					for _, value := range []string{apiKey, accessID, accessSecret, tc.base} {
						if strings.Contains(err.Error(), value) {
							t.Fatal("configuration error contains input")
						}
					}
				} else if c := meta.(*upstream.Client); c.APIBase != tc.base || c.APIKey != apiKey || !c.InsecureSkipVerify {
					t.Fatal("disabled configuration changed the upstream client")
				}
			})
		}
	})

	t.Run("startup error is safe", func(t *testing.T) {
		p := upstream.Provider()
		wrapAccessConfigure(p, func(*url.URL, *http.Transport, string, string, string) (*accessProxy, error) {
			return nil, errors.New(accessSecret)
		})
		_, err := configureAccessTestProvider(p, accessConfigData(t, p, httpsBase, apiKey, accessID, accessSecret, false))
		if err == nil || strings.Contains(err.Error(), accessSecret) {
			t.Fatal("proxy startup error was missing or exposed sensitive input")
		}
	})

	t.Run("codegen does not start a proxy", func(t *testing.T) {
		p := upstream.Provider()
		wrapAccessConfigure(p, nil)
		_, err := configureAccessTestProvider(p, accessConfigData(t, p, httpsBase, apiKey, accessID, accessSecret, false))
		if err == nil {
			t.Fatal("Access configuration unexpectedly succeeded without a runtime starter")
		}
	})

	t.Run("isolated request paths and cleanup", func(t *testing.T) {
		configure := func(prefix string) (*schema.Provider, *upstream.Client, func(), *atomic.Int32) {
			t.Helper()
			var calls atomic.Int32
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				for name, want := range map[string]string{
					"X-Api-Key": prefix + apiKey, "CF-Access-Client-Id": prefix + accessID,
					"CF-Access-Client-Secret": prefix + accessSecret,
				} {
					if !slices.Equal(r.Header.Values(name), []string{want}) {
						t.Errorf("origin did not receive exactly the configured %s", name)
					}
				}
				if r.Method != http.MethodGet {
					t.Error("origin did not receive GET")
				}
				switch r.URL.RequestURI() {
				case "/" + prefix + "/team/list?user_id=a%2Bb":
					_, _ = io.WriteString(w, `[{"team_id":"fixture-team"}]`)
				case "/" + prefix + "/key/info?key=fixture-key-id":
					_, _ = io.WriteString(w, `{"key":"fixture-key-id","info":{"key_alias":"fixture-alias"}}`)
				default:
					t.Error("origin did not receive the expected request URI")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(origin.Close)
			starter := func(target *url.URL, transport *http.Transport, key, id, secret string) (*accessProxy, error) {
				transport.TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
				return newAccessProxy(target, transport, key, id, secret)
			}
			start, cleanup := trackAccessProxies(starter)
			t.Cleanup(cleanup)
			p := upstream.Provider()
			wrapAccessConfigure(p, start)
			data := accessConfigData(t, p, origin.URL+"/"+prefix, prefix+apiKey, prefix+accessID, prefix+accessSecret, false)
			meta, err := configureAccessTestProvider(p, data)
			if err != nil {
				t.Fatal("could not configure Access provider")
			}
			return p, meta.(*upstream.Client), cleanup, &calls
		}
		first, a, cleanupA, callsA := configure("first")
		second, b, _, callsB := configure("second")
		if a.APIBase == b.APIBase || a.APIKey == b.APIKey || a.APIKey == "first"+apiKey || b.APIKey == "second"+apiKey {
			t.Fatal("clients did not receive independent local endpoints and keys")
		}
		for _, pair := range [][2]*upstream.Client{{a, b}, {b, a}} {
			req, err := http.NewRequest(http.MethodGet, pair[0].APIBase+"/team/list?user_id=a%2Bb", nil)
			if err != nil {
				t.Fatal("could not build loopback request")
			}
			req.Header.Set("X-Api-Key", pair[1].APIKey)
			client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal("could not reach loopback endpoint")
			}
			resp.Body.Close()
			client.CloseIdleConnections()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("interchanged key returned status %d, want 401", resp.StatusCode)
			}
		}
		if callsA.Load() != 0 || callsB.Load() != 0 {
			t.Fatal("an interchanged key reached an origin")
		}

		checkReads := func(p *schema.Provider, c *upstream.Client) {
			t.Helper()
			teams := p.DataSourcesMap["litellm_teams"]
			td := schema.TestResourceDataRaw(t, teams.Schema, map[string]interface{}{"user_id": "a+b"})
			if err := teams.Read(td, c); err != nil { //nolint:staticcheck // Upstream registers the legacy callback.
				t.Fatal("teams read failed")
			}
			if ids := td.Get("ids").([]interface{}); !slices.Equal(ids, []interface{}{"fixture-team"}) {
				t.Fatal("teams read did not return origin data")
			}
			key := p.ResourcesMap["litellm_key"]
			kd := schema.TestResourceDataRaw(t, key.Schema, nil)
			kd.SetId("fixture-key-id")
			if diags := key.ReadContext(t.Context(), kd, c); diags.HasError() || kd.Get("key_alias") != "fixture-alias" {
				t.Fatal("key read did not return origin data")
			}
		}
		checkReads(first, a)
		cleanupA()
		conn, err := net.DialTimeout("tcp", strings.TrimPrefix(a.APIBase, "http://"), time.Second)
		if err == nil {
			conn.Close()
			t.Fatal("cleanup did not close the first listener")
		}
		checkReads(second, b)
		if callsA.Load() != 2 || callsB.Load() != 2 {
			t.Fatal("each origin should receive its client's two reads")
		}
	})
}

func configureAccessTestProvider(p *schema.Provider, d *schema.ResourceData) (interface{}, error) {
	return p.ConfigureFunc(d) //nolint:staticcheck // Exercise the upstream callback wrapped by the shim.
}

func accessConfigData(
	t *testing.T, p *schema.Provider, base, key, id, secret string, insecure bool,
) *schema.ResourceData {
	t.Helper()
	return schema.TestResourceDataRaw(t, p.Schema, map[string]interface{}{
		"api_base": base, "api_key": key, "insecure_skip_verify": insecure,
		"cloudflare_access_client_id": id, "cloudflare_access_client_secret": secret,
	})
}
