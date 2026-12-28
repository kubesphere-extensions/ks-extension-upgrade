// Package crds applies the static CRDs bundled in a local Helm chart archive.
// It has no dependency on KubeSphere configuration, resources or component hooks.
package crds

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"time"

	"helm.sh/helm/v3/pkg/chart/loader"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

const (
	FieldManager       = "ks-extension-upgrade-crds"
	maxCompressedBytes = 32 << 20
	maxFileBytes       = 16 << 20
	maxExpandedBytes   = 64 << 20
	maxArchiveEntries  = 10000
	maxArchiveDepth    = 8 // Root archive is depth zero.
)

type manifest struct {
	object *unstructured.Unstructured
	source string
}

// Upgrade prevalidates the entire chart before accessing Kubernetes. The caller
// supplies one deadline for loading, all apply requests and Established polling.
// No CRDs is a successful no-op, even outside a Kubernetes cluster.
func Upgrade(ctx context.Context, chartPath string, logf func(string, ...interface{})) error {
	manifests, err := collect(ctx, chartPath)
	if err != nil {
		return fmt.Errorf("collect CRDs: %w", err)
	}
	if len(manifests) == 0 {
		logf("no CRDs found")
		return nil
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster configuration: %w", err)
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("create CRD client: %w", err)
	}
	return applyAndWait(ctx, client.Resource(apiextensionsv1.SchemeGroupVersion.WithResource("customresourcedefinitions")), manifests, time.Second, logf)
}

func collect(ctx context.Context, chartPath string) ([]manifest, error) {
	// Opening a FIFO read-only would block before f.Stat can reject it. The
	// hook's Linux targets support O_NONBLOCK; regular file reads are unchanged.
	f, err := os.OpenFile(chartPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("chart must be a regular archive file")
	}
	if info.Size() > maxCompressedBytes {
		return nil, fmt.Errorf("compressed chart exceeds %d bytes", maxCompressedBytes)
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, f}, maxCompressedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCompressedBytes {
		return nil, fmt.Errorf("compressed chart exceeds %d bytes", maxCompressedBytes)
	}
	budget := archiveBudget{remaining: maxExpandedBytes}
	if err := budget.check(ctx, data, 0); err != nil {
		return nil, fmt.Errorf("archive limits: %w", err)
	}
	// Use the original, already bounded bytes: Helm retains its own path and
	// chart validation. Nothing is extracted to disk or rewritten in /charts.
	ch, err := loader.LoadArchive(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	byName := make(map[string]manifest)
	for _, file := range ch.CRDObjects() {
		reader := yaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(file.File.Data)))
		for document := 1; ; document++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var object map[string]interface{}
			data, err := reader.Read()
			if err == io.EOF {
				break
			}
			source := fmt.Sprintf("%s document %d", file.Filename, document)
			if err == nil {
				err = yaml.UnmarshalStrict(data, &object)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", source, err)
			}
			if object == nil { // Empty documents and explicit nulls.
				continue
			}
			obj := &unstructured.Unstructured{Object: object}
			if err := validate(obj); err != nil {
				return nil, fmt.Errorf("%s: %w", source, err)
			}
			name := obj.GetName()
			if previous, ok := byName[name]; ok {
				if !reflect.DeepEqual(previous.object.Object, object) {
					return nil, fmt.Errorf("conflicting CRD %q: %s and %s", name, previous.source, source)
				}
				continue
			}
			byName[name] = manifest{object: obj, source: source}
		}
	}
	result := make([]manifest, 0, len(byName))
	for _, m := range byName {
		result = append(result, m)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].object.GetName() < result[j].object.GetName() })
	return result, ctx.Err()
}

func validate(obj *unstructured.Unstructured) error {
	if obj.GetAPIVersion() != "apiextensions.k8s.io/v1" || obj.GetKind() != "CustomResourceDefinition" {
		return fmt.Errorf("expected apiextensions.k8s.io/v1 CustomResourceDefinition")
	}
	name, _, err := unstructured.NestedString(obj.Object, "metadata", "name")
	if err != nil || name == "" || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return fmt.Errorf("invalid metadata.name %q", name)
	}
	group, _, err := unstructured.NestedString(obj.Object, "spec", "group")
	if err != nil || group == "" {
		return fmt.Errorf("CRD %s: spec.group must be a nonempty string", name)
	}
	plural, _, err := unstructured.NestedString(obj.Object, "spec", "names", "plural")
	if err != nil || plural == "" || name != plural+"."+group {
		return fmt.Errorf("CRD %s: metadata.name must equal spec.names.plural + '.' + spec.group", name)
	}
	namespace, _, err := unstructured.NestedString(obj.Object, "metadata", "namespace")
	if err != nil || namespace != "" {
		return fmt.Errorf("CRD %s: metadata.namespace must be empty", name)
	}
	if _, exists := obj.Object["status"]; exists {
		return fmt.Errorf("CRD %s: status must not be supplied", name)
	}
	for _, field := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "managedFields", "selfLink", "generateName"} {
		if _, exists, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", field); exists {
			return fmt.Errorf("CRD %s: metadata.%s must not be supplied", name, field)
		}
	}
	return nil
}

func applyAndWait(ctx context.Context, client dynamic.ResourceInterface, manifests []manifest, interval time.Duration, logf func(string, ...interface{})) error {
	for _, m := range manifests {
		name := m.object.GetName()
		logf("CRD %s: apply (%s)", name, m.source)
		data, err := json.Marshal(m.object.Object)
		if err == nil {
			// Force is deliberately unset. Conflicts require an operator decision.
			_, err = client.Patch(ctx, name, types.ApplyPatchType, data, metav1.PatchOptions{FieldManager: FieldManager})
		}
		if err != nil {
			return fmt.Errorf("CRD %s: apply (%s): %w", name, m.source, err)
		}
	}
	for _, m := range manifests {
		name := m.object.GetName()
		logf("CRD %s: wait for Established", name)
		err := wait.PollUntilContextCancel(ctx, interval, true, func(ctx context.Context) (bool, error) {
			object, err := client.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			crd := &apiextensionsv1.CustomResourceDefinition{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, crd); err != nil {
				return false, fmt.Errorf("decode CRD status: %w", err)
			}
			established := false
			for _, condition := range crd.Status.Conditions {
				if condition.Type == apiextensionsv1.NamesAccepted && condition.Status == apiextensionsv1.ConditionFalse {
					return false, fmt.Errorf("NamesAccepted=False: %s: %s", condition.Reason, condition.Message)
				}
				if condition.Type == apiextensionsv1.Established && condition.Status == apiextensionsv1.ConditionTrue {
					established = true
				}
			}
			return established, nil
		})
		if err != nil {
			return fmt.Errorf("CRD %s: wait (%s): %w", name, m.source, err)
		}
		logf("CRD %s: Established", name)
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}

// Preflight every packaged dependency before invoking Helm's recursive loader.
// The shared budget includes tar headers/padding, packaged bytes in the parent,
// and their expansion, so nesting cannot reset the resource limits.
type archiveBudget struct {
	remaining int64
	entries   int
}

func (b *archiveBudget) check(ctx context.Context, compressed []byte, depth int) error {
	if depth > maxArchiveDepth {
		return fmt.Errorf("packaged dependency depth exceeds %d", maxArchiveDepth)
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return err
	}
	defer gz.Close()
	expanded, err := io.ReadAll(io.LimitReader(contextReader{ctx, gz}, b.remaining+1))
	if err != nil {
		return err
	}
	b.remaining -= int64(len(expanded))
	if b.remaining < 0 {
		return fmt.Errorf("cumulative expanded archives exceed %d bytes", maxExpandedBytes)
	}
	tr := tar.NewReader(bytes.NewReader(expanded))
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		b.entries++
		if b.entries > maxArchiveEntries {
			return fmt.Errorf("archive entries exceed %d", maxArchiveEntries)
		}
		if h.Size > maxFileBytes {
			return fmt.Errorf("file %s exceeds %d bytes", h.Name, maxFileBytes)
		}
		// Normalize Windows paths just as Helm does. Expanded subcharts can also
		// contain packaged children at deeper charts/ paths.
		delimiter := "/"
		if strings.ContainsRune(h.Name, '\\') {
			delimiter = "\\"
		}
		parts := strings.Split(h.Name, delimiter)
		relative := path.Clean(strings.ReplaceAll(strings.Join(parts[1:], delimiter), delimiter, "/"))
		if strings.HasPrefix(relative, "charts/") && path.Ext(relative) == ".tgz" {
			child, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := b.check(ctx, child, depth+1); err != nil {
				return fmt.Errorf("%s: %w", h.Name, err)
			}
		}
	}
}
