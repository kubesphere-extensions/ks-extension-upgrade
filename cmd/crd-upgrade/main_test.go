package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kubesphere-extensions/upgrade/pkg/crds"
	"github.com/stretchr/testify/require"
)

func TestInputValidationDoesNotExecute(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{name: "missing action", want: "unsupported HOOK_ACTION"},
		{name: "unknown action", env: map[string]string{"HOOK_ACTION": "other"}, want: "unsupported HOOK_ACTION"},
		{name: "uninstall", env: map[string]string{"HOOK_ACTION": "uninstall"}, want: "unsupported HOOK_ACTION"},
		{name: "missing path", env: map[string]string{"HOOK_ACTION": "install"}, want: "CHART_PATH is required"},
		{name: "invalid timeout", args: []string{"--timeout=bad"}, want: "invalid value"},
		{name: "zero timeout", args: []string{"--timeout=0"}, want: "positive --timeout"},
		{name: "negative timeout", args: []string{"--timeout=-1s"}, want: "positive --timeout"},
		{name: "unknown flag", args: []string{"--invalid"}, want: "flag provided but not defined"},
		{name: "positional argument", args: []string{"extra"}, want: "no positional arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			code := run(context.Background(), tc.args, func(key string) string { return tc.env[key] }, &output,
				func(context.Context, string, func(string, ...interface{})) error {
					t.Fatal("invalid input reached upgrade")
					return nil
				})
			require.Equal(t, 1, code)
			require.Contains(t, output.String(), tc.want)
		})
	}
}

func TestCommandDeadlineAndFailurePropagation(t *testing.T) {
	env := map[string]string{"HOOK_ACTION": "upgrade", "CHART_PATH": "/charts/test.tgz", "RELEASE_NAME": "demo"}
	var output bytes.Buffer
	code := run(context.Background(), []string{"--timeout=20ms"}, func(key string) string { return env[key] }, &output,
		func(ctx context.Context, path string, logf func(string, ...interface{})) error {
			require.Equal(t, "/charts/test.tgz", path)
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.WithinDuration(t, time.Now().Add(20*time.Millisecond), deadline, 20*time.Millisecond)
			<-ctx.Done()
			return ctx.Err()
		})
	require.Equal(t, 1, code)
	require.Contains(t, output.String(), "context deadline exceeded")
	require.Contains(t, output.String(), `release="demo"`)
	code = run(context.Background(), nil, func(key string) string { return env[key] }, &output,
		func(context.Context, string, func(string, ...interface{})) error {
			return errors.New("API apply rejected: forbidden")
		})
	require.Equal(t, 1, code)
	require.Contains(t, output.String(), "API apply rejected: forbidden")
}

func localChart(t *testing.T, crd string) string {
	t.Helper()
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	tw := tar.NewWriter(gz)
	for name, data := range map[string]string{
		"test/Chart.yaml":  "apiVersion: v2\nname: test\nversion: 1.0.0\n",
		"test/crds/a.yaml": crd,
	} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0444, Size: int64(len(data))}))
		_, err := io.WriteString(tw, data)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	filename := filepath.Join(t.TempDir(), "chart.tgz")
	require.NoError(t, os.WriteFile(filename, output.Bytes(), 0444))
	return filename
}

// Exercise main's os.Exit using the test binary, without compiling a binary for
// every test case. The helper calls the same production main entry point.
func TestEntrypointHelper(t *testing.T) {
	if os.Getenv("CRD_UPGRADE_TEST_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			main()
		}
	}
	os.Exit(2)
}

func TestEntrypointExitCodes(t *testing.T) {
	validCRD := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    plural: widgets
`
	fifo := filepath.Join(t.TempDir(), "chart.fifo")
	require.NoError(t, syscall.Mkfifo(fifo, 0600))
	for _, tc := range []struct {
		name, action, path, want string
		code                     int
	}{
		{name: "install empty", action: "install", path: localChart(t, ""), want: "no CRDs found"},
		{name: "upgrade empty", action: "upgrade", path: localChart(t, "# empty\n---\n"), want: "completed"},
		{name: "unknown", action: "unknown", code: 1, want: "unsupported HOOK_ACTION"},
		{name: "uninstall", action: "uninstall", code: 1, want: "unsupported HOOK_ACTION"},
		{name: "missing chart", action: "install", code: 1, want: "CHART_PATH is required"},
		{name: "unreadable chart", action: "install", path: filepath.Join(t.TempDir(), "missing"), code: 1, want: "collect CRDs"},
		{name: "FIFO chart", action: "install", path: fifo, code: 1, want: "regular archive file"},
		{name: "invalid CRD", action: "install", path: localChart(t, "kind: ConfigMap"), code: 1, want: "expected apiextensions"},
		{name: "connection configuration", action: "install", path: localChart(t, validCRD), code: 1, want: "in-cluster configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEntrypointHelper$", "--")
			for _, value := range os.Environ() {
				key, _, _ := strings.Cut(value, "=")
				if key != "HOOK_ACTION" && key != "CHART_PATH" && key != "CRD_UPGRADE_TEST_HELPER" && key != "KUBERNETES_SERVICE_HOST" && key != "KUBERNETES_SERVICE_PORT" {
					command.Env = append(command.Env, value)
				}
			}
			command.Env = append(command.Env, "CRD_UPGRADE_TEST_HELPER=1", "HOOK_ACTION="+tc.action, "CHART_PATH="+tc.path)
			output, err := command.CombinedOutput()
			code := 0
			if err != nil {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				code = exit.ExitCode()
			}
			require.Equal(t, tc.code, code, "%s", output)
			require.Contains(t, string(output), tc.want)
		})
	}
}

func TestHelp(t *testing.T) {
	var output bytes.Buffer
	require.Zero(t, run(context.Background(), []string{"--help"}, os.Getenv, &output, crds.Upgrade))
	require.Contains(t, output.String(), "timeout")
}
