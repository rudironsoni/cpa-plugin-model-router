package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/tidwall/gjson"
)

func (p credentialPool) route() modelRoute {
	return modelRoute{Alias: p.Alias, Strategy: p.Strategy, CooldownSeconds: p.CooldownSeconds}
}

type poolAccount struct {
	pluginapi.HostAuthModels
	blocked bool
	recent  int64
}

// The models callback includes runtime API keys that may be absent from the
// file list. Only use the latter as supplemental health and load information.
func hostPoolAccounts() ([]poolAccount, error) {
	creds, err := hostCredentials()
	if err != nil {
		return nil, err
	}
	data, err := callHost(pluginabi.MethodHostAuthList, struct{}{})
	if err != nil {
		return nil, err
	}
	var list struct{ Files []pluginapi.HostAuthFileEntry }
	if err = json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	byID := make(map[string]pluginapi.HostAuthFileEntry)
	for _, entry := range list.Files {
		byID[entry.ID] = entry
	}
	var result []poolAccount
	now := time.Now()
	for _, cred := range creds {
		e := byID[cred.ID]
		a := poolAccount{HostAuthModels: cred, blocked: e.Disabled || (e.Unavailable && (e.NextRetryAfter.IsZero() || e.NextRetryAfter.After(now)))}
		for _, window := range e.RecentRequests {
			a.recent += window.Success + window.Failed
		}
		result = append(result, a)
	}
	slices.SortStableFunc(result, func(a, b poolAccount) int { return cmp.Compare(a.AuthIndex, b.AuthIndex) })
	return result, nil
}

type poolCandidate struct {
	published string
	authIndex string
	dispatchKey
	bucket          string
	dedupKey        string
	priority, order int
	recent          int64
	latency         time.Duration
}

type sessionKey [32]byte

func poolSession(req pluginapi.ExecutorRequest, body []byte, alias string) sessionKey {
	info, _ := session.ExtractSessionInfo(req.Headers, body, req.Metadata)
	// An account alone cannot distinguish simultaneous conversations.
	if strings.HasPrefix(info.SessionID, "user:") {
		info.SessionID = ""
	}
	id := firstNonEmpty(info.SessionID, executorMetadata(req, "canonical_session_id"), session.DerivedID(req.Metadata))
	if id == "" {
		return sessionKey{}
	}
	caller := firstNonEmpty(executorMetadata(req, pluginapi.CallerScopeMetadataKey), clientCredential(req.Headers))
	raw, _ := json.Marshal([]string{caller, alias, id, info.ParentSessionID, info.AgentName})
	return sha256.Sum256(raw)
}

// Conservative text budget. Reject media whose decoded token cost is unknown.
func approvalBudget(body []byte) int64 {
	if hasMedia(gjson.ParseBytes(body)) {
		return -1
	}
	var reserve int64
	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens", "generationConfig.maxOutputTokens"} {
		reserve = max(reserve, gjson.GetBytes(body, field).Int())
	}
	return int64(len(body)) + reserve
}

func hasMedia(value gjson.Result) bool {
	if !value.IsObject() && !value.IsArray() {
		return false
	}
	media := false
	value.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "type":
			switch v.Str {
			case "image", "image_url", "input_image", "input_audio", "document", "input_file", "file":
				media = true
			}
		case "inlineData", "fileData", "inline_data", "file_data":
			media = true
		}
		media = media || hasMedia(v)
		return !media
	})
	return media
}

func (run *routeExecution) planPool(pool credentialPool, accounts []poolAccount) []poolCandidate {
	approved := map[[3]string]bool{}
	var budget int64
	if len(run.plugin.config.Approvals) > 0 {
		budget = approvalBudget(run.body.body)
	}
	for _, a := range run.plugin.config.Approvals {
		approved[[3]string{a.Provider, a.AuthIndex, a.Model}] = budget >= 0 && budget <= int64(a.ContextTokens)
	}
	resolve := run.plugin.aliases.resolver(pool.Alias)
	var plan []poolCandidate
	for order, t := range pool.Targets {
		for _, a := range accounts {
			if a.blocked || a.ID == "" || routeKey(a.Provider) != t.Provider || (t.AuthIndex != "" && t.AuthIndex != a.AuthIndex) || (t.RequiresModel != "" && !slices.Contains(a.Models, t.RequiresModel)) {
				continue
			}
			for _, m := range t.Models {
				if !slices.Contains(a.Models, m) {
					continue
				}
				physical := m
				if m == pool.Alias && (pool.Strategy == "quota-optimized" || t.QualifiedOnly) {
					physical = resolve(a)
				}
				if physical == "" || (t.QualifiedOnly && !approved[[3]string{t.Provider, a.AuthIndex, physical}]) {
					continue
				}
				c := poolCandidate{authIndex: a.AuthIndex, dispatchKey: dispatchKey{provider: t.Provider, authID: a.ID, model: physical}, priority: t.Priority, order: order, recent: a.recent, bucket: t.Bucket, dedupKey: t.DedupKey}
				if physical != m {
					c.published = m
				}
				if t.Native {
					c.authID = ""
				}
				plan = append(plan, c)
			}
		}
	}
	return plan
}
