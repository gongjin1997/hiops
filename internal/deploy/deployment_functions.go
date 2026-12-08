package deploy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"io"
	"math/big"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// DeploymentFunctionScope is the already authorized execution context. The
// supplied scope and resolver must belong to this deployment and target.
type DeploymentFunctionScope struct {
	Environment, App, Actor, StepType, ResourceTag string
	// ResourceTagPresent distinguishes an explicitly empty tag from an
	// absent tag when the resolver needs the original selector.
	ResourceTagPresent bool
}

// DeploymentFunctionResolver provides only the capabilities approved for the
// current step. Dictionary returns the first dicExtValue1. GlobalParameter
// handles the legacy IAC_PARAM indirection. A nil value represents a missing
// result. TargetToken is for the registered execution target's credential.
type DeploymentFunctionResolver struct {
	Dictionary       func(context.Context, DeploymentFunctionScope, string) (*string, error)
	GlobalParameter  func(context.Context, DeploymentFunctionScope, string) (*string, error)
	ResourcePassword func(context.Context, DeploymentFunctionScope, string) (resourcePresent bool, value *string, err error)
	TargetToken      func(context.Context, DeploymentFunctionScope) (*string, error)
}

const (
	ecsPasswordSpecial   = "-_=+[{}]<>?%@^"
	dbPasswordSpecial    = "~!@#%^*-_=+?"
	redisPasswordSpecial = "-_=+{}<>?@^*&!"
)

var (
	deploymentFunctionPattern       = regexp.MustCompile(`\{Fn::(\w+)(?:\((?:(\w+)(?:,\w+)?)?\))?\}`)
	errDeploymentFunctionArgs       = errors.New("部署函数参数无效")
	errDeploymentFunctionCapability = errors.New("部署函数未获授权或所需能力不可用")
	errDeploymentFunctionValue      = errors.New("部署函数未得到可用的值")
	errDeploymentFunctionRandom     = errors.New("生成部署随机值失败")
	errDeploymentFunctionBody       = errors.New("部署函数执行参数不是有效的 JSON 对象")
)

// resolveDeploymentFunctions returns a private copy of the execution body.
// Quote every replacement as JSON string content so a dictionary value or
// target credential cannot add fields or alter the shape of the body.
func resolveDeploymentFunctions(ctx context.Context, body document, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver) (document, error) {
	if scope.StepType == "" {
		scope.StepType = body.string("stepType")
	}
	if scope.ResourceTag == "" && !scope.ResourceTagPresent {
		scope.ResourceTag = body.string("resourceTag")
		scope.ResourceTagPresent = body["resourceTag"] != nil
	}
	scope.ResourceTagPresent = scope.ResourceTagPresent || scope.ResourceTag != ""
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, errDeploymentFunctionBody
	}
	rendered, err := renderDeploymentFunctions(ctx, string(raw), scope, resolver, true)
	if err != nil {
		return nil, err
	}
	resolved, err := decodeJSONDocument([]byte(rendered))
	if err != nil {
		return nil, errDeploymentFunctionBody
	}
	return resolved, nil
}

func decodeJSONDocument(raw []byte) (document, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := readStrictJSONValue(d, 0)
	obj, ok := v.(map[string]any)
	if err != nil || !ok {
		return nil, errors.New("对象结构无效")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("对象后仍有内容")
	}
	return obj, nil
}

func readStrictJSONValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("JSON 层级过深")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if _, seen := obj[name]; !ok || seen || strings.ContainsRune(name, 0) {
				return nil, errors.New("JSON 对象键重复或无效")
			}
			obj[name], err = readStrictJSONValue(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return obj, err
	case json.Delim('['):
		elements := make([]any, 0)
		for d.More() {
			value, err := readStrictJSONValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			elements = append(elements, value)
		}
		_, err = d.Token()
		return elements, err
	default:
		if raw, ok := t.(string); ok && strings.ContainsRune(raw, 0) {
			return nil, errors.New("JSON 文本含空字符")
		}
		return t, nil
	}
}

// resolveDeploymentFunctionText expands only the original matches in text.
// Callers can use it for an already approved text field or template.
func resolveDeploymentFunctionText(ctx context.Context, text string, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver) (string, error) {
	return renderDeploymentFunctions(ctx, text, scope, resolver, false)
}

func hasDeploymentFunction(text string) bool {
	for _, match := range deploymentFunctionPattern.FindAllStringSubmatch(text, -1) {
		if isDeploymentFunction(match[1]) {
			return true
		}
	}
	return false
}

func isDeploymentFunction(name string) bool {
	switch name {
	case "envVal", "randomPass", "randomEcsPwd", httpx.LegacyFnRandomDBPwd, "randomRedisPwd", "getToken":
		return true
	default:
		return false
	}
}

func renderDeploymentFunctions(ctx context.Context, text string, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver, jsonString bool) (string, error) {
	return renderDeploymentFunctionText(ctx, text, scope, resolver, jsonString, -1)
}

func resolveBoundedDeploymentFunctionText(ctx context.Context, text string, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver, limit int) (string, error) {
	return renderDeploymentFunctionText(ctx, text, scope, resolver, false, limit)
}

func renderDeploymentFunctionText(ctx context.Context, text string, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver, jsonString bool, limit int) (string, error) {
	last := 0
	var rendered strings.Builder
	for _, indices := range deploymentFunctionPattern.FindAllStringSubmatchIndex(text, -1) {
		hit := text[indices[0]:indices[1]]
		name := text[indices[2]:indices[3]]
		if !isDeploymentFunction(name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		arg := ""
		if indices[4] >= 0 {
			arg = text[indices[4]:indices[5]]
		}
		if name == "envVal" && !strings.HasSuffix(hit, ")}") {
			return "", errDeploymentFunctionArgs
		}
		value, err := evaluateDeploymentFunction(ctx, name, arg, scope, resolver)
		if err != nil {
			return "", err
		}
		if jsonString {
			encoded, _ := json.Marshal(value)
			value = string(encoded[1 : len(encoded)-1])
		}
		if limit >= 0 && rendered.Len()+indices[0]-last+len(value) > limit {
			return "", errDeploymentFunctionBody
		}
		rendered.WriteString(text[last:indices[0]])
		rendered.WriteString(value)
		last = indices[1]
	}
	if limit >= 0 && rendered.Len()+len(text)-last > limit {
		return "", errDeploymentFunctionBody
	}
	if last == 0 {
		return text, nil
	}
	rendered.WriteString(text[last:])
	return rendered.String(), nil
}

func evaluateDeploymentFunction(ctx context.Context, name, arg string, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver) (string, error) {
	switch name {
	case "envVal":
		return deploymentDictionaryValue(ctx, scope, arg, resolver)
	case "randomPass":
		return deploymentResourcePassword(ctx, scope, resolver)
	case "randomEcsPwd":
		return deploymentRandomPassword(ecsPasswordSpecial)
	case httpx.LegacyFnRandomDBPwd:
		return deploymentRandomPassword(dbPasswordSpecial)
	case "randomRedisPwd":
		return deploymentRandomPassword(redisPasswordSpecial)
	case "getToken":
		if resolver.TargetToken == nil {
			return "", errDeploymentFunctionCapability
		}
		return deploymentFunctionValue(resolver.TargetToken(ctx, scope))
	}
	return "", errDeploymentFunctionArgs
}

func deploymentDictionaryValue(ctx context.Context, scope DeploymentFunctionScope, code string, resolver DeploymentFunctionResolver) (string, error) {
	if resolver.Dictionary == nil {
		return "", errDeploymentFunctionCapability
	}
	value, err := deploymentFunctionValue(resolver.Dictionary(ctx, scope, code))
	if err != nil || !strings.HasPrefix(value, "IAC_PARAM") || len(value) == len("IAC_PARAM") ||
		strings.ContainsAny(value, "\r\n\u0085\u2028\u2029") {
		return value, err
	}
	// DictionaryUtils uses Java substring(10, length - 1) after its
	// IAC_PARAM(.+) match. The slice deliberately follows UTF-16 indexing.
	units := utf16.Encode([]rune(value))
	if len(units) < 11 {
		return "", errDeploymentFunctionArgs
	}
	if resolver.GlobalParameter == nil {
		return "", errDeploymentFunctionCapability
	}
	return deploymentFunctionValue(resolver.GlobalParameter(ctx, scope, string(utf16.Decode(units[10:len(units)-1]))))
}

func deploymentResourcePassword(ctx context.Context, scope DeploymentFunctionScope, resolver DeploymentFunctionResolver) (string, error) {
	var key, special string
	switch scope.StepType {
	case "createEcs":
		key, special = "adminPass", ecsPasswordSpecial
	case "dnsBind":
		key, special = "redisPass", redisPasswordSpecial
	case httpx.LegacyStepDBOp:
		key, special = "dbPass", dbPasswordSpecial
	default:
		return "", errDeploymentFunctionArgs
	}
	if resolver.ResourcePassword != nil {
		found, value, err := resolver.ResourcePassword(ctx, scope, key)
		if found || err != nil {
			return deploymentFunctionValue(value, err)
		}
	} else if scope.ResourceTagPresent || scope.ResourceTag != "" {
		return "", errDeploymentFunctionCapability
	}
	return deploymentRandomPassword(special)
}

func deploymentFunctionValue(value *string, err error) (string, error) {
	switch {
	case errors.Is(err, context.Canceled):
		return "", context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return "", context.DeadlineExceeded
	case err != nil:
		return "", errDeploymentFunctionCapability
	case value == nil || !utf8.ValidString(*value):
		return "", errDeploymentFunctionValue
	default:
		return *value, nil
	}
}

// Reproduce the release's randomStr(0, 12, special) cut points and shuffle.
// Two distinct cut points always give digits and lowercase letters. The
// second cut can leave no uppercase letters in the original distribution.
func deploymentRandomPassword(special string) (string, error) {
	const length = 12
	specialSize, err := deploymentRandomIndex(2)
	if err != nil {
		return "", err
	}
	specialSize++
	cutRange := length - specialSize
	first, err := deploymentRandomIndex(cutRange)
	if err != nil {
		return "", err
	}
	second, err := deploymentRandomIndex(cutRange - 1)
	if err != nil {
		return "", err
	}
	if second >= first {
		second++
	}
	first, second = min(first, second), max(first, second)
	pieces := []struct {
		size int
		set  string
	}{
		{first + 1, "0123456789"},
		{second - first, "abcdefghijklmnopqrstuvwxyz"},
		{length - specialSize - 1 - second, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		{specialSize, special},
	}
	out := make([]byte, 0, length)
	for _, piece := range pieces {
		for range piece.size {
			index, err := deploymentRandomIndex(len(piece.set))
			if err != nil {
				return "", err
			}
			out = append(out, piece.set[index])
		}
	}
	for i := len(out) - 1; i > 0; i-- {
		index, err := deploymentRandomIndex(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[index] = out[index], out[i]
	}
	return string(out), nil
}

func deploymentRandomIndex(limit int) (int, error) {
	index, err := rand.Int(rand.Reader, big.NewInt(int64(limit)))
	if err != nil {
		return 0, errDeploymentFunctionRandom
	}
	return int(index.Int64()), nil
}
