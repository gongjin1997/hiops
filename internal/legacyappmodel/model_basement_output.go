package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"strings"
)

func basementOutputMatches(input document, hosts []document) bool {
	if input.string("type") != "hosts" {
		return false
	}
	val, err := json.Marshal(input["value"])
	if err != nil {
		return false
	}
	actual, err := json.Marshal(hosts)
	return err == nil && bytes.Equal(val, actual)
}

func (work *runtimeWork) removeHostOutputAliases(inputs map[string]document, key string) {
	for name, p := range inputs {
		if name == key || p.string("key") == key || p.string("name") == key {
			delete(inputs, name)
			delete(work.minionOutputs, name)
			delete(work.xacOutputs, name)
			delete(work.ecsOutputs, name)
			delete(work.eksOutputs, name)
			delete(work.ecrOutputs, name)
			delete(work.basementOutputs, name)
		}
	}
}

func (work *runtimeWork) publishBasementHosts(inputs map[string]document, key string, hosts []document) {
	work.removeHostOutputAliases(inputs, key)
	if work.basementOutputs == nil {
		work.basementOutputs = make(map[string][]document)
	}
	work.basementOutputs[key] = hosts
	inputs[key] = document{"key": key, "name": key, "type": "hosts", "value": hosts}
}

func basementSecretField(key string) bool {
	switch strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", "")) {
	case "pwd", "password", "passwd", "auth", "authorization", "token", "accesstoken", "refreshtoken", "secret", "clientsecret", "privatekey", "credential", "credentials":
		return true
	}
	return false
}

// A published batch retains the original host order and descriptive fields.
// Login material nested inside an imported host stays out of the public job.
func publicBasementValue(v any) any {
	switch h := v.(type) {
	case document:
		return publicBasementValue(map[string]any(h))
	case map[string]any:
		copy := make(map[string]any, len(h))
		for k, item := range h {
			if !basementSecretField(k) {
				copy[k] = publicBasementValue(item)
			}
		}
		return copy
	case []any:
		copy := make([]any, len(h))
		for i, item := range h {
			copy[i] = publicBasementValue(item)
		}
		return copy
	}
	return v
}

func publicBasementHosts(hosts []document) []any {
	out := make([]any, len(hosts))
	for i, h := range hosts {
		out[i] = publicBasementValue(h)
	}
	return out
}
