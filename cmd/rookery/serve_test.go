package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeRejectsInvalidAutostartBudget(t *testing.T) {
	t.Setenv("ROOKERY_CONFIG", "")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "zero batch size", args: []string{"-autostart-batch-size", "0"}, want: "-autostart-batch-size"},
		{name: "non-numeric batch size", args: []string{"-autostart-batch-size", "many"}, want: "-autostart-batch-size"},
		{name: "negative batch delay", args: []string{"-autostart-batch-delay", "-1s"}, want: "-autostart-batch-delay"},
		{name: "invalid batch delay", args: []string{"-autostart-batch-delay", "soon"}, want: "-autostart-batch-delay"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := runServe(test.args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestServeRejectsInvalidAutostartConfig(t *testing.T) {
	t.Setenv("ROOKERY_CONFIG", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("api:\n  autostart_batch_delay: soon\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runServe([]string{"-config", path})
	if err == nil || !strings.Contains(err.Error(), "invalid duration") {
		t.Fatalf("error = %v, want invalid duration", err)
	}
}

func TestServeReadsAutostartBatchSizeFromConfig(t *testing.T) {
	t.Setenv("ROOKERY_CONFIG", "")
	root := t.TempDir()
	path := filepath.Join(root, "config.yaml")
	if err := os.WriteFile(path, []byte("api:\n  autostart_batch_size: 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runServe([]string{
		"-config", path,
		"-db", filepath.Join(root, "rookery.db"),
		"-addr", "127.0.0.1:0",
		"-pki-dir", filepath.Join(root, "pki"),
		"-pki-mode", "invalid",
		"-mtls-addr", "127.0.0.1:0",
		"-grpc-mtls-addr", "",
		"-run-dir", filepath.Join(root, "run"),
		"-lightvm-dir", filepath.Join(root, "lightvm"),
		"-memif-dir", filepath.Join(root, "memif"),
		"-vhost-dir", filepath.Join(root, "vhost"),
		"-cgroup-root", filepath.Join(root, "cgroup"),
		"-vpp-socket", filepath.Join(root, "vpp.sock"),
		"-vnf-addr", "unix://" + filepath.Join(root, "vnfs.sock"),
		"-qemu-bin", "/bin/true",
		"-buildah-bin", "/bin/true",
		"-virtiofsd-bin", "/bin/true",
		"-log-level", "error",
	})
	if err == nil || !strings.Contains(err.Error(), "PKI mode") {
		t.Fatalf("error = %v, want invalid PKI mode", err)
	}
}

func TestServeRejectsInvalidPKIMode(t *testing.T) {
	t.Setenv("ROOKERY_CONFIG", "")
	root := t.TempDir()
	err := runServe([]string{
		"-db", filepath.Join(root, "rookery.db"),
		"-addr", "127.0.0.1:0",
		"-pki-dir", filepath.Join(root, "pki"),
		"-pki-mode", "invalid",
		"-mtls-addr", "127.0.0.1:0",
		"-grpc-mtls-addr", "",
		"-run-dir", filepath.Join(root, "run"),
		"-lightvm-dir", filepath.Join(root, "lightvm"),
		"-memif-dir", filepath.Join(root, "memif"),
		"-vhost-dir", filepath.Join(root, "vhost"),
		"-cgroup-root", filepath.Join(root, "cgroup"),
		"-vpp-socket", filepath.Join(root, "vpp.sock"),
		"-vnf-addr", "unix://" + filepath.Join(root, "vnfs.sock"),
		"-qemu-bin", "/bin/true",
		"-buildah-bin", "/bin/true",
		"-virtiofsd-bin", "/bin/true",
		"-log-level", "error",
	})
	if err == nil || !strings.Contains(err.Error(), "prepare mTLS certificates") {
		t.Fatalf("error = %v, want mTLS certificate error", err)
	}
	if !strings.Contains(err.Error(), "PKI mode") {
		t.Fatalf("error = %v, want invalid PKI mode", err)
	}
}
