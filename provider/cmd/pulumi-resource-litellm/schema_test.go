package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestCloudflareAccessCredentialsInSchema(t *testing.T) {
	type property struct {
		Type   string `json:"type"`
		Secret bool   `json:"secret"`
	}
	var spec struct {
		Config struct {
			Variables map[string]property `json:"variables"`
			Required  []string            `json:"required"`
		} `json:"config"`
		Provider struct {
			InputProperties map[string]property `json:"inputProperties"`
			RequiredInputs  []string            `json:"requiredInputs"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(pulumiSchema, &spec); err != nil {
		t.Fatal("could not decode embedded schema")
	}

	for _, section := range []struct {
		name       string
		properties map[string]property
		required   []string
	}{
		{"config.variables", spec.Config.Variables, spec.Config.Required},
		{"provider.inputProperties", spec.Provider.InputProperties, spec.Provider.RequiredInputs},
	} {
		for _, name := range []string{"cloudflareAccessClientId", "cloudflareAccessClientSecret"} {
			t.Run(section.name+"/"+name, func(t *testing.T) {
				if got, ok := section.properties[name]; !ok {
					t.Fatal("property is missing")
				} else if got != (property{Type: "string", Secret: true}) {
					t.Errorf("property = %+v, want a secret string", got)
				}
				if slices.Contains(section.required, name) {
					t.Error("property must be optional")
				}
			})
		}
	}
}
