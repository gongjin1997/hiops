// Package k8s implements platform-controlled Kubernetes container service deployment
// (User Decision D1 / P5-19 / Issue 34). The platform server communicates directly
// with the Kubernetes API Server under outbound & keyring policies without node Agent relay.
package k8s

// Schema defines Migration v152: expands env_integrations.kind CHECK constraint to allow
// platform and environment Kubernetes cluster integrations ('k8s_cluster').
const Schema = `
ALTER TABLE env_integrations DROP CONSTRAINT IF EXISTS env_integrations_kind_check;
ALTER TABLE env_integrations ADD CONSTRAINT env_integrations_kind_check
 CHECK (kind IN ('object_store','software_object_store','oci_registry','delivery_storage','upstream_defaults','k8s_cluster'));
`
