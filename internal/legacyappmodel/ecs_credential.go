package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"liveops/internal/legacyobject"
)

const (
	ecsCredentialFamily = "liveops_ecs_model_credential"
	ecsCredentialPrefix = "LiveOpsECSCredential:"
	ecsLegacyMaskPrefix = ecsCredentialPrefix + "keep:"
)

var errECSCredential = modelError("ECS 开机口令不可用，请重新填写或使用部署参数")

func ecsCredentialHandle(value string) bool {
	return strings.HasPrefix(value, ecsCredentialPrefix)
}

func ecsCredentialExpression(field string) bool {
	for _, pattern := range []func(string) []int{parameter.FindStringIndex, csbStackFunction.FindStringIndex} {
		if match := pattern(field); len(match) == 2 && match[0] == 0 && match[1] == len(field) {
			return true
		}
	}
	return false
}

func ecsCredentialDocumentID(app, modelID string) string {
	return resourceNetworkID("ecs-model-credentials-v1", app, modelID)
}

func ecsCredentialBinding(app, modelID, handle string) string {
	return resourceNetworkID("ecs-model-credential-v1", app, modelID, handle)
}

func readECSCredentials(ctx context.Context, tx *sql.Tx, app, modelID string) (document, error) {
	record, err := findDocument(ctx, tx, ecsCredentialFamily, ecsCredentialDocumentID(app, modelID), "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return document{}, nil
	}
	if err != nil {
		return nil, errECSCredential
	}
	values, ok := record["values"].(map[string]any)
	if !ok || record.string("modelId") != modelID {
		return nil, errECSCredential
	}
	return document(values), nil
}

func openECSCredential(ctx context.Context, tx *sql.Tx, installationKey, app, modelID, handle string, values document) (string, error) {
	id := strings.TrimPrefix(handle, ecsCredentialPrefix)
	if !ecsCredentialHandle(handle) || !validXACAttempt(id) {
		return "", errECSCredential
	}
	raw, err := base64.StdEncoding.DecodeString(values.string(id))
	if err != nil || len(raw) == 0 {
		return "", errECSCredential
	}
	value, err := legacyobject.OpenWorkInput(ctx, tx, installationKey, ecsCredentialBinding(app, modelID, handle), raw)
	if err != nil || value == "" || ecsCredentialHandle(value) {
		return "", errECSCredential
	}
	return value, nil
}

func (s service) ecsPlanPassword(ctx context.Context, tx *sql.Tx, app, modelID, field string) (string, error) {
	if !ecsCredentialHandle(field) {
		// Historical saved models held their literal here.
		return field, nil
	}
	if app == "" || modelID == "" {
		return "", errECSCredential
	}
	values, err := readECSCredentials(ctx, tx, app, modelID)
	if err != nil {
		return "", err
	}
	return openECSCredential(ctx, tx, s.credentialKey, app, modelID, field, values)
}

func ecsLegacyMask(app, modelID string, position int) string {
	return ecsLegacyMaskPrefix + resourceNetworkID("ecs-legacy-edit-v1", app, modelID, fmt.Sprint(position))
}

func persistECSCredentials(ctx context.Context, tx *sql.Tx, installationKey, app, modelID string, model document, previous, steps []document) error {
	oldLiterals := make(map[string]string)
	hasOldReferences := false
	for i, step := range previous {
		if step.string("stepType") != ecsStepType {
			continue
		}
		field := step.string("adminPass")
		switch {
		case ecsCredentialHandle(field):
			hasOldReferences = true
		case field != "" && !ecsCredentialExpression(field):
			oldLiterals[ecsLegacyMask(app, modelID, i)] = field
		}
	}
	var oldValues document
	var key *legacyobject.WorkInputKey
	values := document{}
	parameterSteps := slices.Clone(steps)
	for index, step := range steps {
		if step.string("stepType") != ecsStepType {
			continue
		}
		field := step.string("adminPass")
		if field == "" || ecsCredentialExpression(field) {
			continue
		}
		if strings.HasPrefix(field, ecsLegacyMaskPrefix) {
			var ok bool
			field, ok = oldLiterals[field]
			if !ok {
				return errECSCredential
			}
		}
		if ecsCredentialHandle(field) {
			if !hasOldReferences {
				return errECSCredential
			}
			if oldValues == nil {
				var err error
				oldValues, err = readECSCredentials(ctx, tx, app, modelID)
				if err != nil {
					return err
				}
			}
			plain, err := openECSCredential(ctx, tx, installationKey, app, modelID, field, oldValues)
			if err != nil {
				return err
			}
			effective := maps.Clone(step)
			effective["adminPass"] = plain
			parameterSteps[index] = effective
			id := strings.TrimPrefix(field, ecsCredentialPrefix)
			values[id] = oldValues[id]
			continue
		}
		if key == nil {
			found, err := legacyobject.SelectWorkInputKey(ctx, tx, installationKey)
			if err != nil {
				return errECSCredential
			}
			key = &found
		}
		id := strings.ReplaceAll(uuid(), "-", "")
		handle := ecsCredentialPrefix + id
		raw, err := key.Seal(ecsCredentialBinding(app, modelID, handle), field)
		if err != nil {
			return errECSCredential
		}
		effective := maps.Clone(step)
		effective["adminPass"] = field
		parameterSteps[index] = effective
		step["adminPass"] = handle
		values[id] = base64.StdEncoding.EncodeToString(raw)
	}
	if len(values) == 0 {
		if hasOldReferences {
			return deleteECSCredentials(ctx, tx, app, modelID)
		}
		return nil
	}
	model["stepParams"], model["assAmIds"] = deriveParameters(parameterSteps)
	return saveDocument(ctx, tx, ecsCredentialFamily, ecsCredentialDocumentID(app, modelID), document{"appId": app, "modelId": modelID, "values": values})
}

func deleteECSCredentials(ctx context.Context, tx *sql.Tx, app, modelID string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3", ecsCredentialFamily, ecsCredentialDocumentID(app, modelID), app)
	return err
}

func projectECSCredentials(model document, editable bool) {
	steps := model.objects("steps")
	changed := false
	for index, step := range steps {
		if step.string("stepType") != ecsStepType {
			continue
		}
		field := step.string("adminPass")
		if field == "" || ecsCredentialExpression(field) {
			continue
		}
		if editable {
			if !ecsCredentialHandle(field) {
				step["adminPass"] = ecsLegacyMask(model.string("appId"), model.string("amId"), index)
			}
			continue
		}
		param := fmt.Sprintf("ecsAdminPass_%s_%d", resourceNetworkID("ecs-portable-password-v1", model.string("amId"))[:12], index+1)
		step["adminPass"] = "${" + param + "}"
		changed = true
	}
	if changed {
		model["stepParams"], _ = deriveParameters(steps)
	}
}
