package httpx_test

import (
	"encoding/json"
	"errors"
	"testing"

	"hiops/internal/httpx"
)

type jsonFieldStep struct {
	DependsOn []string `json:"dependsOn"`
	Inner     struct {
		N []int `json:"n"`
	} `json:"inner"`
}

type jsonFieldBase struct {
	Hosts []string `json:"hosts"`
}

type jsonFieldRequest struct {
	jsonFieldBase
	Steps  []jsonFieldStep   `json:"steps"`
	Params map[string]int    `json:"params"`
	Matrix [][]int           `json:"matrix"`
	Ptr    *jsonFieldStep    `json:"ptr"`
	Raw    json.RawMessage   `json:"raw"`
	Named  map[string]string `json:"named,omitempty"`
}

// 422 的字段路径不随 Go 版本变化：Go 1.26 和 Go 1.27 对同一个错误给出的 Field 不同，归一后一致。
func TestJSONTypeFieldSameOnEveryGoVersion(t *testing.T) {
	cases := []struct {
		name, want string
		reported   []string // Go 1.26、Go 1.27 和带内嵌结构名的写法
	}{
		{"数组元素类型错", "hosts", []string{"hosts", "hosts.1", "jsonFieldBase.hosts"}},
		{"整个字段类型错", "hosts", []string{"hosts"}},
		{"数组里结构的数组", "steps.dependsOn", []string{"steps.dependsOn", "steps.0.dependsOn.1"}},
		{"多层嵌套", "steps.inner.n", []string{"steps.inner.n", "steps.1.inner.n.1"}},
		{"映射的值", "params", []string{"params", "params.key"}},
		{"数组的数组", "matrix", []string{"matrix", "matrix.0.2"}},
		{"指针", "ptr.dependsOn", []string{"ptr.dependsOn", "ptr.dependsOn.0"}},
	}
	for _, tc := range cases {
		for _, field := range tc.reported {
			got := httpx.JSONTypeField(&jsonFieldRequest{}, &json.UnmarshalTypeError{Field: field})
			if got != tc.want {
				t.Errorf("%s: Field %q -> %q, want %q", tc.name, field, got, tc.want)
			}
		}
	}
	if got := httpx.JSONTypeField(&jsonFieldRequest{}, nil); got != "" {
		t.Fatalf("nil error -> %q", got)
	}
	if got := httpx.JSONTypeField(&jsonFieldRequest{}, &json.UnmarshalTypeError{}); got != "" {
		t.Fatalf("empty field -> %q", got)
	}
}

// 用当前工具链真实解码，结果和上面的约定一致。
func TestJSONTypeFieldFromDecoder(t *testing.T) {
	for body, want := range map[string]string{
		`{"hosts":["a",1]}`:                      "hosts",
		`{"steps":[{"dependsOn":["a",2]}]}`:      "steps.dependsOn",
		`{"steps":[{},{"inner":{"n":[1,"x"]}}]}`: "steps.inner.n",
		`{"params":{"k":"v"}}`:                   "params",
		`{"matrix":[[1],[2,"x"]]}`:               "matrix",
		`{"hosts":"x"}`:                          "hosts",
	} {
		var dst jsonFieldRequest
		var typeErr *json.UnmarshalTypeError
		if err := json.Unmarshal([]byte(body), &dst); !errors.As(err, &typeErr) {
			t.Fatalf("%s: want UnmarshalTypeError, got %v", body, err)
		}
		if got := httpx.JSONTypeField(&dst, typeErr); got != want {
			t.Errorf("%s: %q -> %q, want %q", body, typeErr.Field, got, want)
		}
	}
}
