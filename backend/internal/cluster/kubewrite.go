package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	"sigs.k8s.io/yaml"
)

// Write operations on Kubernetes resources: delete, edit as YAML, scale,
// restart and exec.

type kubeKind struct {
	prefix   string // API group/version prefix
	resource string
	editable bool
}

var kubeKinds = map[string]kubeKind{
	"pods":        {"/api/v1", "pods", false},
	"services":    {"/api/v1", "services", true},
	"configmaps":  {"/api/v1", "configmaps", true},
	"secrets":     {"/api/v1", "secrets", false}, // values are never exposed, so no edit
	"deployments": {"/apis/apps/v1", "deployments", true},
	"httproutes":  {"/apis/gateway.networking.k8s.io/v1", "httproutes", true},
}

// ErrUnsupportedKind is returned for an unknown or non-editable kind.
var ErrUnsupportedKind = errors.New("unsupported resource kind for this operation")

func kindPath(kind, ns, name string, needEdit bool) (string, error) {
	k, ok := kubeKinds[kind]
	if !ok || (needEdit && !k.editable) {
		return "", ErrUnsupportedKind
	}

	return fmt.Sprintf("%s/namespaces/%s/%s/%s", k.prefix, ns, k.resource, name), nil
}

// KubeDelete deletes one resource.
func (c *Cluster) KubeDelete(ctx context.Context, kind, ns, name string) error {
	path, err := kindPath(kind, ns, name, false)
	if err != nil {
		return err
	}

	kc, err := c.Kube(ctx)
	if err != nil {
		return err
	}

	return kc.CoreV1().RESTClient().Delete().AbsPath(path).Do(ctx).Error()
}

// KubeGetYAML returns a resource as YAML (without managedFields).
func (c *Cluster) KubeGetYAML(ctx context.Context, kind, ns, name string) (string, error) {
	path, err := kindPath(kind, ns, name, true)
	if err != nil {
		return "", err
	}

	kc, err := c.Kube(ctx)
	if err != nil {
		return "", err
	}

	raw, err := kc.CoreV1().RESTClient().Get().AbsPath(path).DoRaw(ctx)
	if err != nil {
		return "", err
	}

	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", err
	}

	if md, ok := obj["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}

	out, err := yaml.Marshal(obj)

	return string(out), err
}

// KubeApplyYAML replaces a resource with the given YAML. The YAML must keep
// the same kind-path, name and namespace, and carry the resourceVersion it was
// read with so concurrent changes are rejected instead of overwritten.
func (c *Cluster) KubeApplyYAML(ctx context.Context, kind, ns, name, text string) error {
	path, err := kindPath(kind, ns, name, true)
	if err != nil {
		return err
	}

	js, err := yaml.YAMLToJSON([]byte(text))
	if err != nil {
		return fmt.Errorf("invalid YAML: %w", err)
	}

	var obj struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}

	if err := json.Unmarshal(js, &obj); err != nil {
		return fmt.Errorf("invalid YAML: %w", err)
	}

	if obj.Metadata.Name != name || (obj.Metadata.Namespace != "" && obj.Metadata.Namespace != ns) {
		return errors.New("name and namespace cannot be changed")
	}

	kc, err := c.Kube(ctx)
	if err != nil {
		return err
	}

	return kc.CoreV1().RESTClient().Put().AbsPath(path).
		SetHeader("Content-Type", "application/json").Body(js).Do(ctx).Error()
}

// KubeScale sets a deployment's replica count.
func (c *Cluster) KubeScale(ctx context.Context, ns, name string, replicas int32) error {
	kc, err := c.Kube(ctx)
	if err != nil {
		return err
	}

	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"replicas": replicas}})
	_, err = kc.AppsV1().Deployments(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})

	return err
}

// KubeRestart triggers a rolling restart, like `kubectl rollout restart`.
func (c *Cluster) KubeRestart(ctx context.Context, ns, name string) error {
	kc, err := c.Kube(ctx)
	if err != nil {
		return err
	}

	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339)},
	}}}})
	_, err = kc.AppsV1().Deployments(ns).Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})

	return err
}

// ExecIO is the terminal side of an exec session.
type ExecIO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Resize remotecommand.TerminalSizeQueue
}

// KubeExec runs an interactive command with a TTY in a pod container and
// blocks until it exits or ctx is cancelled.
func (c *Cluster) KubeExec(ctx context.Context, ns, pod, container string, command []string, t ExecIO) error {
	kc, err := c.Kube(ctx)
	if err != nil {
		return err
	}

	cfg, err := c.KubeRESTConfig(ctx)
	if err != nil {
		return err
	}

	req := kc.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container, Command: command, Stdin: true, Stdout: true, TTY: true,
		}, scheme.ParameterCodec)

	ex, err := remotecommand.NewSPDYExecutor(cfg, "POST", req.URL())
	if err != nil {
		return err
	}

	return ex.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin: t.Stdin, Stdout: t.Stdout, Tty: true, TerminalSizeQueue: t.Resize,
	})
}
