package k8s

import (
	"errors"
	"maps"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"

	"hiops/internal/httpx"
)

const secretMask = "已脱敏"

// Never substitute a redaction placeholder back into persisted credentials.
// A replacement revision must explicitly supply the Secret fields.
func containsSecretMask(docs []map[string]any) bool {
	for _, doc := range docs {
		if kind, _, _ := docIdentity(doc, ""); kind != "Secret" {
			continue
		}
		for _, field := range []string{"data", "stringData"} {
			if doc[field] == secretMask {
				return true
			}
			entries, _ := doc[field].(map[string]any)
			for _, value := range entries {
				if value == secretMask {
					return true
				}
			}
		}
	}
	return false
}

// Keep only identity and presence markers. Secret annotations can contain
// copies of data and stringData from previous applies.
func maskedSecret(doc map[string]any) map[string]any {
	_, ns, name := docIdentity(doc, "")
	out := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": ns}}
	for _, field := range []string{"data", "stringData"} {
		if _, ok := doc[field]; ok {
			out[field] = secretMask
		}
	}
	return out
}

func displayYAML(docs []map[string]any) (string, error) {
	var result strings.Builder
	enc := yaml.NewEncoder(&result)
	enc.SetIndent(2)
	for _, doc := range docs {
		if kind, _, _ := docIdentity(doc, ""); kind == "Secret" {
			doc = maskedSecret(doc)
		}
		if err := enc.Encode(doc); err != nil {
			return "", err
		}
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return result.String(), nil
}

// Mask only HTTP copies. Never reserialize ordinary revision text, which is
// also used by the editor to show source positions and revision differences.
func maskRevision(rev *ManifestRevision) {
	if rev == nil {
		return
	}
	docs, err := ValidateManifestYAML([]byte(rev.Content))
	if err != nil {
		rev.Content = secretMask
		return
	}
	for _, doc := range docs {
		if kind, _, _ := docIdentity(doc, ""); kind != "Secret" {
			continue
		}
		original, err := ParseMultiYAMLManifest([]byte(rev.Content))
		rev.Content = secretMask
		if err == nil {
			if text, err := displayYAML(original); err == nil {
				rev.Content = text
			}
		}
		return
	}
}

func writeRevision(w http.ResponseWriter, status int, rev ManifestRevision) {
	maskRevision(&rev)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, status, rev)
}

func previewManifest(content string, opts RenderOptions, masked map[string]string) (ManifestPreview, error) {
	// Bind the digest to the exact, unmodified executor result. Use a separate
	// rendering for display when a value is sensitive, even outside Secret.
	bundle, err := RenderManifests([]byte(content), opts)
	if err != nil {
		return ManifestPreview{}, err
	}
	result := ManifestPreview{RenderDigest: bundle.RenderDigest, EffectiveSpec: opts.Spec,
		Objects: make([]ManifestPreviewObject, 0, len(bundle.Docs)), Warnings: []ManifestPreviewWarning{}}
	if !maps.Equal(opts.Params, masked) {
		opts.Params = masked
		safe, err := RenderManifests([]byte(content), opts)
		if err != nil || len(safe.Docs) != len(bundle.Docs) {
			return ManifestPreview{}, errors.New("无法安全展示渲染结果")
		}
		bundle = safe
	}
	result.RedactedContent, err = displayYAML(bundle.Docs)
	if err != nil {
		return ManifestPreview{}, err
	}
	// A service fallback in the executor can rewrite an image without an
	// exact name match. Warn for that image while showing the actual rewrite.
	named := map[string]bool{}
	for _, a := range opts.VersionArtifacts {
		if strings.EqualFold(strings.TrimSpace(a.Type), "image") {
			if name := imageArtifactName(a); name != "" {
				named[strings.ToLower(name)] = true
			}
		}
	}
	for i, doc := range bundle.Docs {
		kind, ns, name := docIdentity(doc, bundle.Namespace)
		obj := ManifestPreviewObject{Kind: kind, Name: name, Namespace: ns, Images: []string{}}
		spec, _ := doc["spec"].(map[string]any)
		switch kind {
		case "Deployment", "StatefulSet":
			if n, ok := spec["replicas"].(int); ok {
				obj.Replicas = &n
			}
			fallthrough
		case "DaemonSet", "Job", "CronJob":
			pod := workloadPodSpec(spec, kind == "CronJob")
			for _, field := range []string{"initContainers", "containers"} {
				containers, _ := pod[field].([]any)
				for _, v := range containers {
					container, _ := v.(map[string]any)
					image, _ := container["image"].(string)
					if strings.TrimSpace(image) == "" {
						continue
					}
					if !named[strings.ToLower(imageBaseName(image))] {
						result.Warnings = append(result.Warnings, ManifestPreviewWarning{
							Code: "IMAGE_ARTIFACT_UNMATCHED", Message: "当前产品版本没有与此镜像同名的制品，请核对渲染结果",
							ObjectIndex: i, ImageIndex: len(obj.Images),
						})
					}
					obj.Images = append(obj.Images, image)
				}
			}
		}
		result.Objects = append(result.Objects, obj)
	}
	return result, nil
}
