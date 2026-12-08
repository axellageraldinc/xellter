package config

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// legacyConfig is the pre-rewrite shape, read only to migrate it.
type legacyConfig struct {
	Server  Server       `yaml:"server"`
	Kenari  LegacyKenari `yaml:"kenari"`
	Routing struct {
		StickySession *bool `yaml:"sticky_session"`
	} `yaml:"routing"`
	Clients []struct {
		Name    string `yaml:"name"`
		Enabled bool   `yaml:"enabled"`
		KeyHash string `yaml:"key_hash"`
		KeyHint string `yaml:"key_hint"`
		Keys    []struct {
			Name   string `yaml:"name"`
			KeyEnv string `yaml:"key_env"`
		} `yaml:"keys"`
		Note    string   `yaml:"note"`
		Seeded  []string `yaml:"seeded"`
		Presets map[string]struct {
			Modality string   `yaml:"modality"`
			Models   []string `yaml:"models"`
		} `yaml:"presets"`
	} `yaml:"clients"`
}

// Migrate converts a pre-rewrite configuration into the current shape.
func Migrate(data []byte) (*Config, string, error) {
	var old legacyConfig
	if err := yaml.Unmarshal(data, &old); err != nil {
		return nil, "", fmt.Errorf("parse the old config: %w", err)
	}
	c := Default()
	c.Server = old.Server
	lk := old.Kenari
	c.LegacyKenari = &lk
	var notes []string
	for _, oc := range old.Clients {
		cl := Client{Name: oc.Name, Enabled: oc.Enabled, Purpose: "general", KeyHash: oc.KeyHash, KeyHint: oc.KeyHint, Note: oc.Note,
			Names: map[string]ModelName{}}
		for _, k := range oc.Keys {
			cl.LegacyKeys = append(cl.LegacyKeys, Upstream{Name: k.Name, KeyEnv: k.KeyEnv, Provider: "kenari"})
		}
		names := make([]string, 0, len(oc.Presets))
		for n := range oc.Presets {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			op := oc.Presets[n]
			category := op.Modality
			if CategoryOfDefaultName(n) == "" {
				notes = append(notes, fmt.Sprintf("client %s: model name %q has no category in the new shape and was dropped", cl.Name, n))
				continue
			}
			if category == "" {
				category = CategoryOfDefaultName(n)
			}
			p := ModelName{Category: category, Preset: "balanced", Models: append([]string(nil), op.Models...)}
			if old.Routing.StickySession != nil {
				p.Sticky = new(*old.Routing.StickySession)
			}
			cl.Names[n] = p
			if len(p.Models) == 0 {
				notes = append(notes, fmt.Sprintf("client %s: model name %q has an empty pool; pick its models in the panel", cl.Name, n))
			}
		}
		c.Clients = append(c.Clients, cl)
	}
	c.fillDefaults()
	if err := c.Validate(); err != nil {
		return nil, "", err
	}
	if len(notes) == 0 {
		notes = append(notes, "no manual follow-up needed")
	}
	return c, strings.Join(notes, "\n"), nil
}
