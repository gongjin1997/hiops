package legacyappmodel

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIACBuiltinKeepsExactSaltRegistration(t *testing.T) {
	const command = "hostname"
	r := httptest.NewRequest(http.MethodPost, IACExecScriptPath, nil)
	r.SetPathValue("project", "env")
	r.Header.Set("appid", "app")
	r.Header.Set("userid", "actor")
	key := saltCommandKey{"env", "app", "root", sha256.Sum256([]byte(command))}
	calls := 0
	s := service{provider: &Provider{cloudRuntime: &CloudRuntime{catalog: CloudCatalogSettings{SaltAPIKey: "fixture"},
		saltCommands: map[saltCommandKey]saltCommandRegistration{key: {Content: command}}}},
		iacAgent: IACAgentOperations{Observe: func(_ *http.Request, hosts []string, check string) (map[string]string, error) {
			calls++
			if len(hosts) != 1 || hosts[0] != "node" || check != command {
				t.Fatal("the fixed check was changed", hosts, check)
			}
			return map[string]string{"node": "actual"}, nil
		}}}
	in := document{"hosts": []any{"node"}, "command": command}
	if s.useIACBuiltin(r, command) {
		t.Fatal("native default replaced the exact installed Salt registration")
	}
	in["agent"] = "go"
	result, err := s.executeIACScript(r, in)
	if err != nil || result.Code != "200" || calls != 1 {
		t.Fatal("explicit Go did not run the fixed check", result, err, calls)
	}
	in["command"] = "hostname; uname -m"
	if _, err := s.executeIACScript(r, in); err == nil || calls != 1 {
		t.Fatal("explicit Go attempted an arbitrary command")
	}
	delete(in, "agent")
	in["command"] = command
	delete(s.provider.cloudRuntime.saltCommands, key)
	result, err = s.executeIACScript(r, in)
	if err != nil || result.Code != "200" || calls != 2 {
		t.Fatal("without the exact registration the built-in result was unavailable", result, err)
	}
}
