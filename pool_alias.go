package main

import (
	"encoding/json"
	"io"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type aliasSources struct {
	account  func(string) (json.RawMessage, error)
	channels func() (map[string][]pluginapi.ModelAlias, error)
}

func hostAliasSources() aliasSources {
	return aliasSources{
		account: func(index string) (json.RawMessage, error) {
			return callHost(pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: index})
		},
		channels: func() (map[string][]pluginapi.ModelAlias, error) {
			body, err := managementRead("http://127.0.0.1:8317/v0/management/oauth-model-alias")
			if err != nil {
				return nil, err
			}
			defer body.Close()
			return decodeChannels(body)
		},
	}
}

func decodeChannels(r io.Reader) (map[string][]pluginapi.ModelAlias, error) {
	var doc struct {
		Channels map[string][]pluginapi.ModelAlias `json:"oauth-model-alias"`
	}
	err := json.NewDecoder(io.LimitReader(r, 8<<20)).Decode(&doc)
	return doc.Channels, err
}

// Keep source resolution request-local. A changed mapping must not inherit
// qualification, cooldown or allocation from the previous source.
func (s aliasSources) resolver(alias string) func(poolAccount) string {
	channels := sync.OnceValues(s.channels)
	resolved := map[pilotKey]string{}
	return func(a poolAccount) string {
		key := pilotKey{routeKey(a.Provider), a.AuthIndex}
		if model, ok := resolved[key]; ok {
			return model
		}
		resolved[key] = ""
		if a.AuthIndex == "" || s.account == nil {
			return ""
		}
		raw, err := s.account(a.AuthIndex)
		defer clear(raw)
		if err != nil {
			return ""
		}
		// The host returns a credential envelope. Decode only routing fields.
		var entry struct {
			Index string `json:"auth_index"`
			Data  *struct {
				Canonical []pluginapi.ModelAlias `json:"model_aliases"`
				Legacy    []pluginapi.ModelAlias `json:"model-aliases"`
				Models    []json.RawMessage      `json:"models"`
			} `json:"json"`
		}
		if json.Unmarshal(raw, &entry) != nil || entry.Index != a.AuthIndex || entry.Data == nil {
			return ""
		}
		local := append(entry.Data.Canonical, entry.Data.Legacy...)
		for _, item := range entry.Data.Models {
			var m pluginapi.ModelAlias
			if len(item) > 0 && item[0] == '{' {
				if json.Unmarshal(item, &m) != nil {
					return ""
				}
				local = append(local, m)
			}
		}
		name, found := lookupAlias(local, alias)
		if !found && s.channels != nil {
			global, err := channels()
			if err != nil {
				return ""
			}
			name, _ = lookupAlias(global[key.provider], alias)
		}
		resolved[key] = name
		return name
	}
}

func lookupAlias(rules []pluginapi.ModelAlias, alias string) (string, bool) {
	name := ""
	for _, rule := range rules {
		if !strings.EqualFold(strings.TrimSpace(rule.Alias), alias) {
			continue
		}
		source := strings.TrimSpace(rule.Name)
		if source == "" || strings.EqualFold(source, alias) || name != "" && name != source {
			return "", true
		}
		name = source
	}
	return name, name != ""
}
