package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, "models")
	os.MkdirAll(p, 0o755)
	if err := os.WriteFile(filepath.Join(p, name+".yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const gpuModel = "runtime: gpu\nparams: 35\ndescription: d\nttl: 600\ncmd: >-\n  /app/llama-server --port 9999\n  -m /models/a.gguf -ngl 999\n"
const cpuModel = "runtime: cpu\nparams: 4\ndescription: d\nttl: 600\ncmd: >-\n  /app/llama-server --port 9999\n  -m /models/b.gguf -ngl 0 -t 8\n"

func TestModelsAreSplitByRuntime(t *testing.T) {
	d := t.TempDir()
	write(t, d, "big", gpuModel)
	write(t, d, "small", cpuModel)
	out, bad, err := build(d)
	if err != nil || len(bad) > 0 {
		t.Fatalf("err=%v bad=%v", err, bad)
	}
	if !strings.Contains(string(out["config-gpu.yaml"]), "big:") || strings.Contains(string(out["config-gpu.yaml"]), "small:") {
		t.Errorf("gpu config wrong:\n%s", out["config-gpu.yaml"])
	}
	if !strings.Contains(string(out["config-cpu.yaml"]), "small:") || strings.Contains(string(out["config-cpu.yaml"]), "big:") {
		t.Errorf("cpu config wrong:\n%s", out["config-cpu.yaml"])
	}
	if !strings.Contains(string(out["config-gpu.yaml"]), "cmd: /app/llama-server --port 9999 -m /models/a.gguf -ngl 999") {
		t.Errorf("cmd not folded to one line:\n%s", out["config-gpu.yaml"])
	}
}

func TestCPUModelWithoutNglZeroIsRejected(t *testing.T) {
	d := t.TempDir()
	write(t, d, "oops", strings.Replace(cpuModel, "-ngl 0 -t 8", "-ngl 999", 1))
	_, bad, _ := build(d)
	if len(bad) == 0 || !strings.Contains(bad[0], "-ngl 0") {
		t.Fatalf("bad = %v", bad)
	}
}

func TestOtherMistakesAreRejected(t *testing.T) {
	cases := map[string]string{
		"runtime": strings.Replace(gpuModel, "runtime: gpu", "runtime: tpu", 1),
		"ttl":     strings.Replace(gpuModel, "ttl: 600", "ttl: 0", 1),
		"port":    strings.Replace(gpuModel, "--port 9999", "--port 8080", 1),
		"model":   strings.Replace(gpuModel, "-m /models/a.gguf", "-m /tmp/a.gguf", 1),
		"unknown": gpuModel + "colour: red\n",
		"params":  strings.Replace(gpuModel, "params: 35", "params: 0", 1),
		"bigcpu":  strings.Replace(cpuModel, "params: 4", "params: 30", 1),
	}
	for name, body := range cases {
		d := t.TempDir()
		write(t, d, "m", body)
		_, bad, _ := build(d)
		if len(bad) == 0 {
			t.Errorf("%s: mistake not caught", name)
		}
	}
}

const basaltModel = "runtime: gpu\nparams: 35\ndescription: d\nttl: 600\ncmd: >-\n  basalt serve /models/q.basalt\n  --max-context 524288 --kv int8 --host 127.0.0.1 --port 9999\n"

func TestBasaltModelsAreAccepted(t *testing.T) {
	d := t.TempDir()
	write(t, d, "q", basaltModel)
	out, bad, err := build(d)
	if err != nil || len(bad) > 0 {
		t.Fatalf("err=%v bad=%v", err, bad)
	}
	g := string(out["config-gpu.yaml"])
	if !strings.Contains(g, "cmd: basalt serve /models/q.basalt --max-context 524288") || !strings.Contains(g, "context_length: 524288") {
		t.Errorf("basalt model not generated as expected:\n%s", g)
	}
	for name, body := range map[string]string{
		"outside /models": strings.Replace(basaltModel, "/models/q.basalt", "/tmp/q.basalt", 1),
		"on the cpu":      strings.Replace(basaltModel, "runtime: gpu", "runtime: cpu", 1),
		"other port":      strings.Replace(basaltModel, "--port 9999", "--port 8080", 1),
	} {
		d := t.TempDir()
		write(t, d, "q", body)
		if _, bad, _ := build(d); len(bad) == 0 {
			t.Errorf("%s: mistake not caught", name)
		}
	}
}

func TestNoModelsIsAnError(t *testing.T) {
	if _, _, err := build(t.TempDir()); err == nil {
		t.Fatal("empty directory must fail, a check that sees nothing must not pass")
	}
}

func TestOutputIsStable(t *testing.T) {
	d := t.TempDir()
	write(t, d, "a", gpuModel)
	write(t, d, "b", gpuModel)
	x, _, _ := build(d)
	y, _, _ := build(d)
	if string(x["config-gpu.yaml"]) != string(y["config-gpu.yaml"]) {
		t.Fatal("generator output changes between runs")
	}
}

func TestConfidentialModelsGetAGatewayThatKeepsNothing(t *testing.T) {
	d := t.TempDir()
	write(t, d, "secret", gpuModel+"confidential: true\n")
	write(t, d, "open", strings.Replace(gpuModel, "a.gguf", "c.gguf", 1))
	out, bad, err := build(d)
	if err != nil || len(bad) > 0 {
		t.Fatalf("err=%v bad=%v", err, bad)
	}
	c := string(out["config-confidential.yaml"])
	if !strings.Contains(c, "secret:") || strings.Contains(c, "open:") {
		t.Errorf("confidential config has the wrong models:\n%s", c)
	}
	for _, want := range []string{"captureBuffer: 0", "logToStdout: none", "logLevel: warn"} {
		if !strings.Contains(c, want) {
			t.Errorf("confidential config lacks %q:\n%s", want, c)
		}
	}
	if !strings.Contains(string(out["config-gpu.yaml"]), "secret:") {
		t.Errorf("a confidential model is still served by the normal gateway")
	}
	d2 := t.TempDir()
	write(t, d2, "x", cpuModel+"confidential: true\n")
	if _, bad, _ := build(d2); len(bad) == 0 || !strings.Contains(bad[0], "runtime must be gpu") {
		t.Fatalf("confidential cpu model passed: %v", bad)
	}
}

func TestContextLengthIsPublished(t *testing.T) {
	for cmd, want := range map[string]int{
		"/app/llama-server --port 9999 -m /models/a.gguf --ctx-size 524288 --parallel 1": 524288,
		"/app/llama-server --port 9999 -m /models/a.gguf -c 65536 -np 4":                 16384,
		"/app/llama-server --port 9999 -m /models/a.gguf -c 65536 -np 4 --kv-unified":    65536,
		"/app/llama-server --port 9999 -m /models/a.gguf":                                0,
		"basalt serve /models/q.basalt --max-context 524288 --kv int8 --port 9999":       524288,
	} {
		if got := contextLength(cmd); got != want {
			t.Errorf("%s: %d, want %d", cmd, got, want)
		}
	}
	d := t.TempDir()
	write(t, d, "big", strings.Replace(gpuModel, "-ngl 999", "-ngl 999 --ctx-size 131072", 1))
	out, _, _ := build(d)
	if !strings.Contains(string(out["config-gpu.yaml"]), "context_length: 131072") {
		t.Errorf("no context_length:\n%s", out["config-gpu.yaml"])
	}
}

func TestPrivateOnlyModelsAreNotOnTheNormalGateway(t *testing.T) {
	d := t.TempDir()
	write(t, d, "secret", gpuModel+"private-only: true\n")
	out, bad, err := build(d)
	if err != nil || len(bad) > 0 {
		t.Fatalf("err=%v bad=%v", err, bad)
	}
	if !strings.Contains(string(out["config-confidential.yaml"]), "secret:") {
		t.Errorf("a private-only model is missing from the confidential gateway")
	}
	if strings.Contains(string(out["config-gpu.yaml"]), "secret:") {
		t.Errorf("a private-only model is on the normal gateway, whose logs would keep its prompts")
	}
	d2 := t.TempDir()
	write(t, d2, "x", cpuModel+"private-only: true\n")
	if _, bad, _ := build(d2); len(bad) == 0 {
		t.Fatalf("private-only cpu model passed")
	}
}
