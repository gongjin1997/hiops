package runconfig_test

import (
	"context"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

var functionFixtureScope = runconfig.DeploymentFunctionScope{
	Environment: "fixture-env", App: "fixture-app", Actor: "fixture-account", StepType: "createEcs", ResourceTag: "fixture-resource", ResourceTagPresent: true,
}

func TestDeploymentFunctionsOriginalMatchesAndRepeatedReads(t *testing.T) {
	var seen []string
	resolver := runconfig.DeploymentFunctionResolver{
		Dictionary: func(_ context.Context, scope runconfig.DeploymentFunctionScope, code string) (*string, error) {
			if scope != functionFixtureScope {
				t.Fatalf("dictionary lost its caller context: %+v", scope)
			}
			seen = append(seen, code)
			values := []string{"first-$5", "second", "", "{Fn::getToken}"}
			return &values[len(seen)-1], nil
		},
		TargetToken: func(context.Context, runconfig.DeploymentFunctionScope) (*string, error) {
			t.Fatal("replacement, unknown, or malformed text triggered token capability")
			return nil, nil
		},
	}
	input := "{Fn::unknown(A)}:{Fn::envVal(A,B)}:{Fn::envVal(A)}:{Fn::envVal()}:{Fn::envVal(C)}:" +
		"{Fn::envVal(A-B)}:{Fn::envVal(A, B)}:{Fn::envVal(A,B,C)}:{Fn::envVal(字典)}:{Fn::ENVVAL(A)}:{Fn::randomStr(0,12)}"
	want := "{Fn::unknown(A)}:first-$5:second::{Fn::getToken}:" +
		"{Fn::envVal(A-B)}:{Fn::envVal(A, B)}:{Fn::envVal(A,B,C)}:{Fn::envVal(字典)}:{Fn::ENVVAL(A)}:{Fn::randomStr(0,12)}"
	got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), input, functionFixtureScope, resolver)
	if err != nil || got != want || !reflect.DeepEqual(seen, []string{"A", "A", "", "C"}) {
		t.Fatalf("original matches or repeated lookups differ: %q %v %v", got, seen, err)
	}
	if !runconfig.HasDeploymentFunction(input) || runconfig.HasDeploymentFunction("{Fn::randomStr(0,12)} {Fn::envVal(A-B)}") {
		t.Fatal("preflight must distinguish recognized matches from preserved text")
	}
}

func TestDeploymentFunctionsDictionaryIndirectionAndFailure(t *testing.T) {
	t.Setenv("FIXTURE_PRIVATE_ENV", "must-not-read-process-environment")
	if result, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::envVal(FIXTURE_PRIVATE_ENV)}", functionFixtureScope, runconfig.DeploymentFunctionResolver{}); result != "" ||
		!errors.Is(err, runconfig.ErrDeploymentFunctionCapability) {
		t.Fatal("an ungranted dictionary read did not fail closed")
	}
	for _, tc := range []struct {
		name, input, want   string
		keys                []string
		dictionary, global  *string
		dictErr, wantErr    error
		wantDictionaryCalls int
	}{
		{name: "bare envVal", input: "{Fn::envVal}", wantErr: runconfig.ErrDeploymentFunctionArgs},
		{name: "dictionary missing", input: "{Fn::envVal(KEY)}", wantErr: runconfig.ErrDeploymentFunctionValue, wantDictionaryCalls: 1},
		{name: "dictionary empty", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString(""), wantDictionaryCalls: 1},
		{name: "dictionary access error", input: "{Fn::envVal(KEY)}", dictErr: errors.New("private fixture value"), wantErr: runconfig.ErrDeploymentFunctionCapability, wantDictionaryCalls: 1},
		{name: "global lookup", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM(database)"), global: deployFunctionString("resolved"),
			want: "resolved", keys: []string{"database"}, wantDictionaryCalls: 1},
		{name: "uses original UTF-16 indexing", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM[温😀]"), global: deployFunctionString("value"),
			want: "value", keys: []string{"温😀"}, wantDictionaryCalls: 1},
		{name: "matches original permissive delimiter", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM/alpha/"), global: deployFunctionString("plain"),
			want: "plain", keys: []string{"alpha"}, wantDictionaryCalls: 1},
		{name: "empty global key", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM()"), global: deployFunctionString(""),
			keys: []string{""}, wantDictionaryCalls: 1},
		{name: "lookup missing", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM(secret)"),
			keys: []string{"secret"}, wantErr: runconfig.ErrDeploymentFunctionValue, wantDictionaryCalls: 1},
		{name: "indirection not recursive", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM(first)"), global: deployFunctionString("IAC_PARAM(second)"),
			want: "IAC_PARAM(second)", keys: []string{"first"}, wantDictionaryCalls: 1},
		{name: "prefix by itself stays literal", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM"), want: "IAC_PARAM", wantDictionaryCalls: 1},
		{name: "line separator prevents indirection", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAM(alpha)\ntext"),
			want: "IAC_PARAM(alpha)\ntext", wantDictionaryCalls: 1},
		{name: "substring too short", input: "{Fn::envVal(KEY)}", dictionary: deployFunctionString("IAC_PARAMx"),
			wantErr: runconfig.ErrDeploymentFunctionArgs, wantDictionaryCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys []string
			var calls int
			resolver := runconfig.DeploymentFunctionResolver{
				Dictionary: func(context.Context, runconfig.DeploymentFunctionScope, string) (*string, error) {
					calls++
					return tc.dictionary, tc.dictErr
				},
				GlobalParameter: func(_ context.Context, scope runconfig.DeploymentFunctionScope, key string) (*string, error) {
					if scope != functionFixtureScope {
						t.Fatal("global lookup changed the caller context")
					}
					keys = append(keys, key)
					return tc.global, nil
				},
			}
			got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), tc.input, functionFixtureScope, resolver)
			if got != tc.want || !errors.Is(err, tc.wantErr) || !reflect.DeepEqual(keys, tc.keys) || calls != tc.wantDictionaryCalls {
				t.Fatalf("dictionary behavior differs: got=%q error=%v global lookups=%v dictionary calls=%d", got, err, keys, calls)
			}
			if err != nil && strings.Contains(err.Error(), "private fixture value") {
				t.Fatal("resolver returned a private upstream diagnostic")
			}
		})
	}
}

func TestDeploymentFunctionsStructuredCopyAndTargetCredential(t *testing.T) {
	input := contract.Document{"stepType": "createEcs", "resourceTag": "resource-approved",
		"value":                 []any{map[string]any{"credential": "{Fn::getToken(extra,ignored)}/{Fn::getToken()}"}, json.Number("9007199254740993")},
		"{Fn::envVal(OUT_KEY)}": "{Fn::envVal(OUT_VALUE)}",
	}
	const fakeCredential = "fixture\"\\\n-$5"
	var calls int
	scope := runconfig.DeploymentFunctionScope{Environment: "fixture-env", App: "fixture-app", Actor: "fixture-account"}
	resolver := runconfig.DeploymentFunctionResolver{
		Dictionary: func(_ context.Context, _ runconfig.DeploymentFunctionScope, code string) (*string, error) {
			return deployFunctionString(map[string]string{"OUT_KEY": "fixture\"key", "OUT_VALUE": `value","injected":true`}[code]), nil
		},
		TargetToken: func(_ context.Context, got runconfig.DeploymentFunctionScope) (*string, error) {
			if got.Environment != scope.Environment || got.App != scope.App || got.Actor != scope.Actor ||
				got.StepType != "createEcs" || got.ResourceTag != "resource-approved" || !got.ResourceTagPresent {
				t.Fatalf("credential was requested outside the registered execution context: %+v", got)
			}
			calls++
			return deployFunctionString(fakeCredential), nil
		},
	}
	got, err := runconfig.ResolveDeploymentFunctions(t.Context(), input, scope, resolver)
	if err != nil || calls != 2 {
		t.Fatalf("structured function resolution: calls=%d err=%v", calls, err)
	}
	nested := got["value"].([]any)
	if nested[0].(map[string]any)["credential"] != fakeCredential+"/"+fakeCredential ||
		nested[1] != json.Number("9007199254740993") ||
		got["fixture\"key"] != `value","injected":true` || got["injected"] != nil ||
		input["{Fn::envVal(OUT_KEY)}"] != "{Fn::envVal(OUT_VALUE)}" {
		t.Fatal("credential interpolation altered the JSON structure or original input")
	}
	if output, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::getToken}", scope, runconfig.DeploymentFunctionResolver{}); output != "" ||
		!errors.Is(err, runconfig.ErrDeploymentFunctionCapability) {
		t.Fatal("an ungranted target credential request was evaluated")
	}
}

func TestDeploymentFunctionsRandomPasswordsAndResourceReuse(t *testing.T) {
	resolver := runconfig.DeploymentFunctionResolver{}
	for name, special := range map[string]string{
		"randomEcsPwd": runconfig.ECSPasswordSpecial, httpx.LegacyFnRandomDBPwd: runconfig.DBPasswordSpecial, "randomRedisPwd": runconfig.RedisPasswordSpecial,
	} {
		t.Run(name, func(t *testing.T) {
			token := "{Fn::" + name + "}"
			got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), strings.Repeat(token+" ", 40), functionFixtureScope, resolver)
			if err != nil {
				t.Fatal(err)
			}
			values := strings.Fields(got)
			seen := make(map[string]bool)
			for _, value := range values {
				checkDeploymentPassword(t, value, special)
				seen[value] = true
			}
			if len(values) != 40 || len(seen) <= 1 {
				t.Fatal("repeated random functions did not generate independent passwords")
			}
		})
	}
	for _, tc := range []struct{ task, key, special string }{
		{"createEcs", "adminPass", runconfig.ECSPasswordSpecial}, {"dnsBind", "redisPass", runconfig.RedisPasswordSpecial}, {httpx.LegacyStepDBOp, "dbPass", runconfig.DBPasswordSpecial},
	} {
		t.Run(tc.task, func(t *testing.T) {
			scope := functionFixtureScope
			scope.StepType = tc.task
			var reads int
			resolver.ResourcePassword = func(_ context.Context, got runconfig.DeploymentFunctionScope, key string) (bool, *string, error) {
				if got != scope || key != tc.key {
					t.Fatalf("wrong original resource selector or password key: %+v %s", got, key)
				}
				reads++
				return true, deployFunctionString("existing-fixture-value"), nil
			}
			got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::randomPass(unused,ignored)}:{Fn::randomPass}", scope, resolver)
			if err != nil || reads != 2 || got != "existing-fixture-value:existing-fixture-value" {
				t.Fatal("existing resource did not reuse its original password field")
			}
			resolver.ResourcePassword = func(context.Context, runconfig.DeploymentFunctionScope, string) (bool, *string, error) {
				return false, nil, nil
			}
			got, err = runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::randomPass()}", scope, resolver)
			if err != nil {
				t.Fatal(err)
			}
			checkDeploymentPassword(t, got, tc.special)
			resolver.ResourcePassword = func(context.Context, runconfig.DeploymentFunctionScope, string) (bool, *string, error) {
				return true, nil, nil
			}
			if got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::randomPass}", scope, resolver); got != "" ||
				!errors.Is(err, runconfig.ErrDeploymentFunctionValue) {
				t.Fatal("a missing password on a known resource generated a replacement")
			}
		})
	}
	scope := functionFixtureScope
	scope.StepType = "unknown"
	if got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::randomPass}", scope, resolver); got != "" ||
		!errors.Is(err, runconfig.ErrDeploymentFunctionArgs) {
		t.Fatal("an unsupported resource step acquired a password")
	}
	if got, err := runconfig.ResolveDeploymentFunctionText(t.Context(), "{Fn::randomPass}", functionFixtureScope, runconfig.DeploymentFunctionResolver{}); got != "" ||
		!errors.Is(err, runconfig.ErrDeploymentFunctionCapability) {
		t.Fatal("named resource acquired a password without a bound lookup")
	}
}

func TestDeploymentFunctionsPreservesOriginalResourceSelector(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		body := contract.Document{"stepType": "createEcs", "password": "{Fn::randomPass}"}
		if explicit {
			body["resourceTag"] = ""
		}
		var lookups int
		resolver := runconfig.DeploymentFunctionResolver{
			ResourcePassword: func(_ context.Context, scope runconfig.DeploymentFunctionScope, key string) (bool, *string, error) {
				lookups++
				if key != "adminPass" || scope.ResourceTag != "" || scope.ResourceTagPresent != explicit {
					t.Error("missing and explicitly empty selectors were conflated")
				}
				return true, deployFunctionString(""), nil
			},
		}
		result, err := runconfig.ResolveDeploymentFunctions(t.Context(), body, runconfig.DeploymentFunctionScope{}, resolver)
		if err != nil || lookups != 1 || result["password"] != "" {
			t.Fatal("existing empty password did not remain empty when resolving the resource")
		}
	}
	resolver := runconfig.DeploymentFunctionResolver{
		ResourcePassword: func(_ context.Context, scope runconfig.DeploymentFunctionScope, key string) (bool, *string, error) {
			if scope.ResourceTag != "" || !scope.ResourceTagPresent || key != "adminPass" {
				t.Error("body tag overrode the supplied empty selector")
			}
			return true, deployFunctionString("fixture-value"), nil
		},
	}
	result, err := runconfig.ResolveDeploymentFunctions(t.Context(), contract.Document{"resourceTag": "body-selector", "password": "{Fn::randomPass}"},
		runconfig.DeploymentFunctionScope{StepType: "createEcs", ResourceTagPresent: true}, resolver)
	if err != nil || result["password"] != "fixture-value" {
		t.Fatal("authorized resource selector was not resolved")
	}
}

func deployFunctionString(value string) *string {
	return &value
}

func checkDeploymentPassword(t *testing.T, password, special string) {
	t.Helper()
	var digits, lower, punctuation int
	for _, char := range password {
		switch {
		case char >= '0' && char <= '9':
			digits++
		case char >= 'a' && char <= 'z':
			lower++
		case char >= 'A' && char <= 'Z':
		case strings.ContainsRune(special, char):
			punctuation++
		default:
			t.Fatal("random function used a character outside its original alphabet")
		}
	}
	if len(password) != 12 || digits == 0 || lower == 0 || punctuation < 1 || punctuation > 2 {
		t.Fatal("random function violated the original randomStr distribution")
	}
}
