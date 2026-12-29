package crds

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

const chartMetadata = "apiVersion: v2\nname: test\nversion: 1.0.0\n"

func crdYAML(plural string) string {
	return fmt.Sprintf(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: %s.example.com
spec:
  group: example.com
  scope: Namespaced
  names:
    plural: %s
    singular: widget
    kind: Widget
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
`, plural, plural)
}

// All fixtures are generated in memory: no chart downloads or cluster access.
func archive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := files[name]
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0444, Size: int64(len(data))}))
		_, err := tw.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return output.Bytes()
}

func chartFile(t *testing.T, files map[string][]byte) string {
	t.Helper()
	if _, ok := files["test/Chart.yaml"]; !ok {
		files["test/Chart.yaml"] = []byte(chartMetadata)
	}
	return writeArchive(t, archive(t, files))
}

func writeArchive(t *testing.T, data []byte) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "chart.tgz")
	require.NoError(t, os.WriteFile(filename, data, 0444))
	return filename
}

func discardLog(string, ...interface{}) {}

func TestCollectRootDependenciesAndDocuments(t *testing.T) {
	grandchild := archive(t, map[string][]byte{
		"grand/Chart.yaml":  []byte("apiVersion: v2\nname: grand\nversion: 1.0.0\n"),
		"grand/crds/g.json": []byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"grand.example.com"},"spec":{"group":"example.com","names":{"plural":"grand"}}}`),
	})
	child := archive(t, map[string][]byte{
		"child/Chart.yaml":       []byte("apiVersion: v2\nname: child\nversion: 1.0.0\n"),
		"child/crds/c.yaml":      []byte(crdYAML("packed")),
		"child/charts/grand.tgz": grandchild,
	})
	filename := chartFile(t, map[string][]byte{
		"test/Chart.yaml":                               []byte(chartMetadata + "dependencies:\n- name: child\n  version: 1.0.0\n  condition: child.enabled\n  tags: [agent]\n"),
		"test/values.yaml":                              []byte("child:\n  enabled: false\n"),
		"test/crds/root.yaml":                           []byte("# empty\n---\n" + crdYAML("root") + "---\n\n---\n" + crdYAML("second")),
		"test/crds/ignored.txt":                         []byte("not YAML"),
		"test/templates/not-crd.yaml":                   []byte("not YAML either"),
		"test/charts/child.tgz":                         child,
		"test/charts/expanded/Chart.yaml":               []byte("apiVersion: v2\nname: expanded\nversion: 1.0.0\n"),
		"test/charts/expanded/crds/e.yml":               []byte(crdYAML("expanded")),
		"test/charts/expanded/charts/grand/Chart.yaml":  []byte("apiVersion: v2\nname: grand\nversion: 1.0.0\n"),
		"test/charts/expanded/charts/grand/crds/g.yaml": []byte(crdYAML("nested")),
	})
	before, err := os.ReadFile(filename)
	require.NoError(t, err)
	objects, err := collect(context.Background(), filename)
	require.NoError(t, err)
	var names []string
	for _, object := range objects {
		names = append(names, object.object.GetName())
		require.Contains(t, object.source, "document")
	}
	require.Equal(t, []string{"expanded.example.com", "grand.example.com", "nested.example.com", "packed.example.com", "root.example.com", "second.example.com"}, names)
	after, err := os.ReadFile(filename)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestCollectDuplicateObjects(t *testing.T) {
	files := map[string][]byte{
		"test/crds/a.yaml": []byte(crdYAML("widgets")),
		"test/crds/b.yaml": []byte("# same content\n" + strings.Replace(crdYAML("widgets"), "  group: example.com\n  scope: Namespaced", "  scope: Namespaced\n  group: example.com", 1)),
	}
	objects, err := collect(context.Background(), chartFile(t, files))
	require.NoError(t, err)
	require.Len(t, objects, 1)
	files["test/crds/b.yaml"] = []byte(crdYAML("widgets") + "  x-unknown-field: keep-me\n")
	_, err = collect(context.Background(), chartFile(t, files))
	require.ErrorContains(t, err, "conflicting CRD")
	require.ErrorContains(t, err, "a.yaml document 1")
	require.ErrorContains(t, err, "b.yaml document 1")
}

func TestCollectPreservesNumbersAndMixedJSONYAMLDocuments(t *testing.T) {
	data := crdYAML("widgets") + "  x-exact: 9007199254740993\n"
	objects, err := collect(context.Background(), chartFile(t, map[string][]byte{"test/crds/a.yaml": []byte(data)}))
	require.NoError(t, err)
	value, found, err := unstructured.NestedInt64(objects[0].object.Object, "spec", "x-exact")
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 9007199254740993, value)
	encoded, err := json.Marshal(objects[0].object.Object)
	require.NoError(t, err)
	// A JSON first document must not switch the file into JSON-stream mode:
	// subsequent documents still use YAML's --- boundary.
	combined := string(encoded) + "\n---\n" + data
	objects, err = collect(context.Background(), chartFile(t, map[string][]byte{"test/crds/mixed.json": []byte(combined)}))
	require.NoError(t, err)
	require.Len(t, objects, 1)
}

func TestCollectDeduplicatesEquivalentApplyPayloads(t *testing.T) {
	objects, err := collect(context.Background(), chartFile(t, map[string][]byte{
		"test/crds/integer.yaml": []byte(crdYAML("widgets") + "  x-number: 1\n"),
		"test/crds/float.yaml":   []byte(crdYAML("widgets") + "  x-number: 1.0\n"),
	}))
	require.NoError(t, err)
	require.Len(t, objects, 1)
}

func TestCollectRejectsInvalidDocumentsBeforeConnecting(t *testing.T) {
	valid := crdYAML("widgets")
	cases := map[string]string{
		"bad YAML":        "kind: [\n",
		"duplicate field": valid + "kind: CustomResourceDefinition\n",
		"scalar":          "hello",
		"array":           "[]",
		"empty object":    "{}",
		"wrong resource":  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: config\n",
		"old CRD":         strings.Replace(valid, "apiextensions.k8s.io/v1", "apiextensions.k8s.io/v1beta1", 1),
		"list":            "apiVersion: v1\nkind: List\nitems: []",
		"missing name":    strings.Replace(valid, "  name: widgets.example.com\n", "", 1),
		"numeric name":    strings.Replace(valid, "name: widgets.example.com", "name: 123", 1),
		"bad name":        strings.Replace(valid, "name: widgets.example.com", "name: WIDGETS.example.com", 1),
		"mismatched name": strings.Replace(valid, "name: widgets.example.com", "name: other.example.com", 1),
		"namespace":       strings.Replace(valid, "metadata:\n", "metadata:\n  namespace: default\n", 1),
		"status":          valid + "status:\n  storedVersions: [v1]\n",
		"null status":     valid + "status: null\n",
		"server metadata": strings.Replace(valid, "metadata:\n", "metadata:\n  resourceVersion: '1'\n", 1),
	}
	for name, invalid := range cases {
		t.Run(name, func(t *testing.T) {
			filename := chartFile(t, map[string][]byte{"test/crds/all.yaml": []byte(valid + "---\n" + invalid)})
			err := Upgrade(context.Background(), filename, discardLog)
			require.ErrorContains(t, err, "collect CRDs")
			require.ErrorContains(t, err, "document 2")
		})
	}
}

func TestEmptyChartNeedsNeitherValuesNorCluster(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	for _, data := range []string{"", "# comment\n---\n\n---\nnull\n"} {
		filename := chartFile(t, map[string][]byte{"test/crds/empty.yaml": []byte(data)})
		require.NoError(t, Upgrade(context.Background(), filename, discardLog))
	}
	filename := chartFile(t, map[string][]byte{"test/crds/a.yaml": []byte(crdYAML("widgets"))})
	require.ErrorContains(t, Upgrade(context.Background(), filename, discardLog), "in-cluster configuration")
}

func TestArchiveAndChartErrors(t *testing.T) {
	cases := map[string][]byte{
		"not gzip":          []byte("invalid"),
		"no chart metadata": archive(t, map[string][]byte{"test/README": []byte("no chart")}),
		"bad values":        archive(t, map[string][]byte{"test/Chart.yaml": []byte(chartMetadata), "test/values.yaml": []byte("bad: [")}),
		"parent path":       archive(t, map[string][]byte{"test/Chart.yaml": []byte(chartMetadata), "test/../escape.yaml": []byte("invalid")}),
		"absolute path":     archive(t, map[string][]byte{"test/Chart.yaml": []byte(chartMetadata), "test//escape.yaml": []byte("invalid")}),
		"broken dependency": archive(t, map[string][]byte{"test/Chart.yaml": []byte(chartMetadata), "test/charts/bad.tgz": []byte("invalid")}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := collect(context.Background(), writeArchive(t, data))
			require.Error(t, err)
		})
	}
	_, err := collect(context.Background(), t.TempDir())
	require.ErrorContains(t, err, "regular archive")
	_, err = collect(context.Background(), filepath.Join(t.TempDir(), "missing.tgz"))
	require.Error(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = collect(ctx, chartFile(t, map[string][]byte{}))
	require.ErrorIs(t, err, context.Canceled)
}

func TestArchiveResourceLimits(t *testing.T) {
	t.Run("compressed", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "large.tgz")
		f, err := os.Create(filename)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(maxCompressedBytes+1))
		require.NoError(t, f.Close())
		_, err = collect(context.Background(), filename)
		require.ErrorContains(t, err, "compressed chart exceeds")
	})
	t.Run("single file", func(t *testing.T) {
		filename := chartFile(t, map[string][]byte{"test/large": bytes.Repeat([]byte("x"), maxFileBytes+1)})
		_, err := collect(context.Background(), filename)
		require.ErrorContains(t, err, "file test/large exceeds")
	})
	t.Run("expanded", func(t *testing.T) {
		files := map[string][]byte{}
		data := bytes.Repeat([]byte("x"), maxFileBytes)
		for i := 0; i < 5; i++ {
			files[fmt.Sprintf("test/%d", i)] = data
		}
		_, err := collect(context.Background(), chartFile(t, files))
		require.ErrorContains(t, err, "cumulative expanded")
	})
	t.Run("entries", func(t *testing.T) {
		files := map[string][]byte{}
		for i := 0; i < maxArchiveEntries; i++ {
			files[fmt.Sprintf("test/%d", i)] = nil
		}
		_, err := collect(context.Background(), chartFile(t, files))
		require.ErrorContains(t, err, "archive entries exceed")
	})
	t.Run("nested budget", func(t *testing.T) {
		child := archive(t, map[string][]byte{"test/data": bytes.Repeat([]byte("x"), 4096)})
		root := archive(t, map[string][]byte{"test/charts/child.tgz": child})
		budget := archiveBudget{remaining: 7000}
		require.ErrorContains(t, budget.check(context.Background(), root, 0), "cumulative expanded")
	})
	for _, prefix := range []string{"test/charts/", "test/./charts/", "test\\charts\\"} {
		t.Run("depth "+prefix, func(t *testing.T) {
			data := archive(t, map[string][]byte{"test/Chart.yaml": []byte(chartMetadata)})
			for i := 0; i <= maxArchiveDepth; i++ {
				data = archive(t, map[string][]byte{prefix + "child.tgz": data})
			}
			budget := archiveBudget{remaining: maxExpandedBytes}
			require.ErrorContains(t, budget.check(context.Background(), data, 0), "dependency depth exceeds")
		})
	}
}

func apiClient(t *testing.T, handler http.HandlerFunc) dynamic.ResourceInterface {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	require.NoError(t, err)
	return client.Resource(apiextensionsv1.SchemeGroupVersion.WithResource("customresourcedefinitions"))
}

func response(w http.ResponseWriter, name string, conditions string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":%q},"status":{"conditions":%s}}`, name, conditions)
}

const ready = `[{"type":"Established","status":"True"}]`

func testManifests(t *testing.T, names ...string) []manifest {
	t.Helper()
	files := map[string][]byte{}
	for _, name := range names {
		files["test/crds/"+name+".yaml"] = []byte(crdYAML(name))
	}
	objects, err := collect(context.Background(), chartFile(t, files))
	require.NoError(t, err)
	return objects
}

func TestApplyWireProtocolAndDelayedEstablished(t *testing.T) {
	objects := testManifests(t, "widgets")
	var patches, gets atomic.Int32
	requests := make(chan string, 10)
	client := apiClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method
		if r.URL.Path != "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodPatch:
			patches.Add(1)
			if r.Header.Get("Content-Type") != "application/apply-patch+yaml" || r.URL.Query().Get("fieldManager") != FieldManager || r.URL.Query().Get("force") == "true" {
				t.Errorf("unexpected apply request: headers=%v query=%v", r.Header, r.URL.Query())
			}
			var body map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if !reflectObjectsEqual(objects[0].object, body) {
				t.Errorf("payload did not preserve CRD: %v", body)
			}
			response(w, "widgets.example.com", "[]")
		case http.MethodGet:
			if gets.Add(1) < 3 {
				response(w, "widgets.example.com", `[{"type":"Established","status":"False"}]`)
			} else {
				response(w, "widgets.example.com", ready)
			}
		default:
			t.Errorf("unexpected method: %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, applyAndWait(ctx, client, objects, time.Millisecond, discardLog))
	require.EqualValues(t, 1, patches.Load())
	require.EqualValues(t, 3, gets.Load())
	require.Equal(t, "PATCH", <-requests)
}

func reflectObjectsEqual(object *unstructured.Unstructured, body map[string]interface{}) bool {
	a, _ := json.Marshal(object.Object)
	b, _ := json.Marshal(body)
	return bytes.Equal(a, b)
}

func TestApplyFailureStopsWithoutRollback(t *testing.T) {
	for _, code := range []int{403, 409, 422} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var patches, gets atomic.Int32
			client := apiClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					if patches.Add(1) == 1 {
						response(w, "a.example.com", ready)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(code)
					fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","message":"rejected","code":%d}`, code)
					return
				}
				gets.Add(1)
				t.Errorf("unexpected request after partial failure: %s", r.Method)
			})
			err := applyAndWait(context.Background(), client, testManifests(t, "a", "b", "c"), time.Millisecond, discardLog)
			require.ErrorContains(t, err, "CRD b.example.com: apply")
			require.EqualValues(t, 2, patches.Load())
			require.Zero(t, gets.Load())
		})
	}
}

func TestWaitFailures(t *testing.T) {
	cases := []struct {
		name, conditions, want string
		code                   int
	}{
		{name: "names rejected despite Established", conditions: `[{"type":"Established","status":"True"},{"type":"NamesAccepted","status":"False","reason":"Conflict","message":"name in use"}]`, want: "NamesAccepted=False: Conflict: name in use"},
		{name: "pending", conditions: "[]", want: "context deadline exceeded"},
		{name: "not established", conditions: `[{"type":"NamesAccepted","status":"True"},{"type":"Established","status":"False"}]`, want: "context deadline exceeded"},
		{name: "GET forbidden", code: 403, want: "forbidden"},
		{name: "GET missing", code: 404, want: "not found"},
		{name: "malformed status", conditions: `"bad"`, want: "decode CRD status"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := apiClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					response(w, "widgets.example.com", ready)
					return
				}
				if tc.code != 0 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.code)
					fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","message":%q,"code":%d}`, strings.ToLower(http.StatusText(tc.code)), tc.code)
					return
				}
				response(w, "widgets.example.com", tc.conditions)
			})
			objects := testManifests(t, "widgets")
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
			defer cancel()
			err := applyAndWait(ctx, client, objects, time.Millisecond, discardLog)
			require.ErrorContains(t, err, "CRD widgets.example.com: wait")
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestDeadlineCoversApplyAndAllWaits(t *testing.T) {
	for _, blockedMethod := range []string{http.MethodPatch, http.MethodGet} {
		t.Run(blockedMethod, func(t *testing.T) {
			var patches, gets atomic.Int32
			release := make(chan struct{})
			defer close(release)
			client := apiClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					patches.Add(1)
				} else {
					gets.Add(1)
				}
				if r.Method == blockedMethod && strings.HasSuffix(r.URL.Path, "/b.example.com") {
					_, _ = io.Copy(io.Discard, r.Body)
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				response(w, filepath.Base(r.URL.Path), ready)
			})
			objects := testManifests(t, "a", "b", "c")
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err := applyAndWait(ctx, client, objects, time.Millisecond, discardLog)
			require.True(t, errors.Is(err, context.DeadlineExceeded), "%v", err)
			require.ErrorContains(t, err, "CRD b.example.com")
			if blockedMethod == http.MethodPatch {
				require.EqualValues(t, 2, patches.Load())
				require.Zero(t, gets.Load())
			} else {
				require.EqualValues(t, 3, patches.Load())
				require.EqualValues(t, 2, gets.Load())
			}
		})
	}
}

func TestMalformedJSONFails(t *testing.T) {
	filename := chartFile(t, map[string][]byte{"test/crds/a.json": []byte(`{"kind":`)})
	_, err := collect(context.Background(), filename)
	require.Error(t, err)
	require.False(t, errors.Is(err, io.EOF))
}
