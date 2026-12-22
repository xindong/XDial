//go:build harmony && arm64

package main

import "C"

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
)

// Apply the independently persisted choice to a draft, retaining all unknown
// document fields. Reordering/deleting scenarios must not shift the selection.
func documentAction(raw, action, input string, selection int) (string, error) {
	if len(raw) > 65536 || selection < 0 {
		return "", errors.New("invalid document")
	}
	if selection > 0 {
		p, err := config.ParseProfile([]byte(raw))
		if err != nil || selection > len(p.Scenarios) {
			return "", errors.New("invalid selection")
		}
		var root map[string]json.RawMessage
		if err = json.Unmarshal([]byte(raw), &root); err != nil {
			return "", err
		}
		root["active_scenario_id"], _ = json.Marshal(p.Scenarios[selection-1].ID)
		data, err := json.Marshal(root)
		if err != nil {
			return "", err
		}
		raw = string(data)
	}
	switch action {
	case "offline_rules":
		return libbox.ListOfflineRuleSets(raw, input)
	case "offline_import":
		var item struct{ Base, ID, Key, Data string }
		if json.Unmarshal([]byte(input), &item) != nil {
			return "", errors.New("invalid import")
		}
		data, err := base64.StdEncoding.DecodeString(item.Data)
		if err != nil || len(data) == 0 || len(data) > 1<<20 {
			return "", errors.New("invalid data")
		}
		return "ok", libbox.ImportOfflineRuleSet(raw, item.ID, item.Key, item.Base, data)
	case "account_status":
		profile, err := config.ParseRuntimeProfile([]byte(raw))
		if err != nil {
			return "", err
		}
		if missingAccount(profile) {
			return "missing", nil
		}
		return "ready", nil
	case "accounts":
		p, err := config.ParseProfile([]byte(raw))
		if err != nil {
			return "", err
		}
		accounts := []homeAccount{}
		for _, l := range p.Lines {
			if l.Type != config.LineTypeVPN || !l.Enabled {
				continue
			}
			account := homeAccount{ID: l.ID, Name: l.Name}
			if l.VPNPassword != "" {
				account.User = l.VPNUsername
			}
			accounts = append(accounts, account)
		}

		out, err := json.Marshal(accounts)
		return string(out), err
	case "account":
		return editAccount(raw, input)
	}
	return "", errors.New("unknown action")
}

//export XDialDocument
func XDialDocument(raw, action, input *C.char, selection C.int) *C.char {
	out, err := documentAction(C.GoString(raw), C.GoString(action), C.GoString(input), int(selection))
	if err != nil {
		return nil
	}
	return C.CString(out)
}

type homeAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	User string `json:"user"`
}

func editAccount(raw, input string) (string, error) {
	var cmd struct{ ID, Username, Password string }
	var doc map[string]json.RawMessage
	var lines []map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &cmd) != nil || cmd.ID == "" ||
		(strings.TrimSpace(cmd.Username) == "") != (cmd.Password == "") ||
		json.Unmarshal([]byte(raw), &doc) != nil || json.Unmarshal(doc["lines"], &lines) != nil {
		return "", errors.New("invalid account")
	}
	for _, line := range lines {
		var id, kind string
		if json.Unmarshal(line["id"], &id) != nil || id != cmd.ID || json.Unmarshal(line["type"], &kind) != nil || kind != "vpn" {
			continue
		}
		if cmd.Password == "" {
			delete(line, "vpn_username")
			delete(line, "vpn_password")
		} else {
			line["vpn_username"], _ = json.Marshal(cmd.Username)
			line["vpn_password"], _ = json.Marshal(cmd.Password)
		}
		doc["lines"], _ = json.Marshal(lines)
		out, err := json.Marshal(doc)
		return string(out), err
	}
	return "", errors.New("account unavailable")
}
