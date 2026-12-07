package legacyappmodel

import "maps"

// The inline DTO supplied variable defaults absent from the stored raw JSON.
// Explicit inputs and the saved-template variant retain their original meaning.
func modelEC2ParameterFields(step document) document {
	if !modelEC2Kind(step.string("stepType")) {
		return step
	}
	inline, err := modelEC2Inline(step, true)
	if err != nil || !inline {
		return step
	}
	fields := maps.Clone(step)
	if fields["hostNumber"] == nil {
		fields["hostNumber"] = "${number}"
	}
	for _, key := range modelEC2InlineFields {
		if modelEC2RequiredInline(key) && fields[key] == nil {
			fields[key] = "${" + key + "}"
		}
	}
	return fields
}

// Old versions sometimes declared the three derived text outputs as external
// inputs and missed implicit fields of inline EC2 models. Limit repairs to
// generated declarations; preserve manually authored types, values and notes.
func normalizeModelEC2Declarations(model document, steps []document) {
	aliases := map[string]bool{}
	implied := map[string]bool{}
	descriptions := map[string]bool{}
	for _, step := range steps {
		if step["disable"] == true {
			continue
		}
		descriptions["["+step.string("stepName")+"]步骤使用参数."] = true
		if !modelEC2Kind(step.string("stepType")) {
			continue
		}
		for _, suffix := range []string{"_hostName", "_ip", "_hostStr"} {
			aliases[step.string("outParam")+suffix] = true
		}
		for k, v := range modelEC2ParameterFields(step) {
			if step[k] != nil {
				continue
			}
			if text, ok := v.(string); ok {
				if m := queryParameter.FindStringSubmatch(text); len(m) == 2 {
					implied[m[1]] = true
				}
			}
		}
	}
	if len(aliases) == 0 {
		return
	}
	current := model.objects("stepParams")
	derived, _ := deriveParameters(steps)
	actual := map[string]bool{}
	for _, param := range derived {
		actual[param.string("name")] = true
	}
	seen := map[string]bool{}
	result := make([]any, 0, len(current))
	changed := false
	for _, param := range current {
		name := param.string("name")
		if aliases[name] && !actual[name] && len(param) == 3 && param.string("type") == "string" && descriptions[param.string("desc")] {
			changed = true
			continue
		}
		result = append(result, map[string]any(param))
		seen[name] = true
	}
	for _, param := range derived {
		if name := param.string("name"); implied[name] && !seen[name] {
			result = append(result, map[string]any(param))
			changed = true
		}
	}
	if changed {
		model["stepParams"] = result
	}
}
