package litellm

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	upstream "github.com/BerriAI/terraform-provider-litellm/litellm"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

type accessProxyStarter func(*url.URL, *http.Transport, string, string, string) (*accessProxy, error)

var errAccessSetup = errors.New("provider configuration failed")

func wrapAccessConfigure(p *schema.Provider, start accessProxyStarter) {
	const idField = "cloudflare_access_client_id"
	const proofField = "cloudflare_access_client_secret"
	p.Schema[idField] = &schema.Schema{
		Type: schema.TypeString, Optional: true, Sensitive: true,
		Description: "The Cloudflare Access service token client ID.",
	}
	p.Schema[proofField] = &schema.Schema{
		Type: schema.TypeString, Optional: true, Sensitive: true,
		Description: "The Cloudflare Access service token client secret.",
	}

	//nolint:staticcheck // Upstream registers the legacy callback.
	configure := p.ConfigureFunc
	p.ConfigureFunc = func(d *schema.ResourceData) (interface{}, error) { //nolint:staticcheck
		id, secret := d.Get(idField).(string), d.Get(proofField).(string)
		if id == "" && secret == "" {
			return configure(d)
		}
		if id == "" || secret == "" || d.Get("insecure_skip_verify").(bool) {
			return nil, errAccessSetup
		}
		base := d.Get("api_base").(string)
		target, err := url.Parse(base)
		if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
			target.RawQuery != "" || target.ForceQuery || strings.Contains(base, "#") {
			return nil, errAccessSetup
		}
		if port := target.Port(); port != "" {
			if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
				return nil, errAccessSetup
			}
		}
		if start == nil {
			return nil, errAccessSetup
		}
		meta, err := configure(d)
		if err != nil {
			return nil, errAccessSetup
		}
		client, ok := meta.(*upstream.Client)
		if !ok || client == nil {
			return nil, errAccessSetup
		}

		transport := &http.Transport{}
		proxy, err := start(target, transport, client.APIKey, id, secret)
		if err != nil {
			return nil, errAccessSetup
		}
		client.APIBase, client.APIKey = proxy.baseURL, proxy.localKey
		return client, nil
	}
}

func trackAccessProxies(start accessProxyStarter) (accessProxyStarter, func()) {
	var mu sync.Mutex
	var closed bool
	var listeners []func()
	return func(target *url.URL, transport *http.Transport, apiKey, id, secret string) (*accessProxy, error) {
			mu.Lock()
			defer mu.Unlock()
			if closed {
				return nil, errAccessSetup
			}
			proxy, err := start(target, transport, apiKey, id, secret)
			if err == nil {
				listeners = append(listeners, func() {
					proxy.Close()
					transport.CloseIdleConnections()
				})
			}
			return proxy, err
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			closed = true
			for _, closeListener := range listeners {
				closeListener()
			}
			listeners = nil
		}
}
