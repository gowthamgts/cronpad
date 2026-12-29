package cronpad

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobsOutputGolden(t *testing.T) {
	fixture := `{"data":[{"id":"job_123","name":"daily report","state":"active","schedule":{"expr":"0 9 * * *","timezone":"UTC"}}],"next_cursor":null}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cp_test" {
			t.Error("missing bearer")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fixture))
	}))
	defer server.Close()
	for _, asJSON := range []bool{false, true} {
		t.Run(map[bool]string{false: "table", true: "json"}[asJSON], func(t *testing.T) {
			cmd := command()
			var out bytes.Buffer
			cmd.SetOut(&out)
			args := []string{"jobs", "--url", server.URL, "--api-key", "cp_test", "list"}
			name := "jobs-table.golden"
			if asJSON {
				args = append(args, "--json")
				name = "jobs-json.golden"
			}
			cmd.SetArgs(args)
			if e := cmd.Execute(); e != nil {
				t.Fatal(e)
			}
			golden, e := os.ReadFile(filepath.Join("testdata", name))
			if e != nil {
				t.Fatal(e)
			}
			if out.String() != string(golden) {
				t.Fatalf("got:\n%swant:\n%s", out.String(), golden)
			}
		})
	}
}
func TestJobsCreateFlagsAndErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			var body map[string]any
			if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
				t.Error(e)
			}
			sink := body["sink"].(map[string]any)
			cfg := sink["config"].(map[string]any)
			if cfg["command"] != "/bin/echo" || cfg["args"].([]any)[0] != "hello world" {
				t.Error(body)
			}
			_, _ = w.Write([]byte(`{"id":"job_1","name":"test","state":"active","schedule":{"expr":"0 9 * * *","timezone":"UTC"}}`))
			return
		}
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"insufficient scope"}}`))
	}))
	defer server.Close()
	t.Setenv("CRONPAD_URL", server.URL)
	t.Setenv("CRONPAD_API_KEY", "env-key")
	cmd := command()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"jobs", "create", "--name", "test", "--schedule", "0 9 * * *", "--command", "/bin/echo", "--arg", "hello world", "--json"})
	if e := cmd.Execute(); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"jobs", "get", "job_1"}, {"jobs", "create", "--name", "test"}, {"jobs", "create", "-f", "missing.json", "--command", "/bin/echo"}} {
		cmd = command()
		cmd.SetArgs(args)
		if e := cmd.Execute(); e == nil {
			t.Fatal("expected error", args)
		} else if args[1] == "get" && e.Error() != "forbidden: insufficient scope" {
			t.Fatal(e)
		}
	}
}
func TestCLIErrorExitCode(t *testing.T) {
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCLIChild$")
	child.Env = append(os.Environ(), "CRONPAD_TEST_CLI_CHILD=1", "CRONPAD_URL=http://127.0.0.1:1", "CRONPAD_API_KEY=")
	output, e := child.CombinedOutput()
	if e == nil {
		t.Fatal("expected nonzero exit")
	}
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "CRONPAD_API_KEY") {
		t.Fatalf("%v %s", e, output)
	}
}
func TestCLIChild(t *testing.T) {
	if os.Getenv("CRONPAD_TEST_CLI_CHILD") != "1" {
		return
	}
	os.Args = []string{"cronpad", "jobs", "get", "missing"}
	Main()
}

func TestCLIJobsUpdateDeleteAndTest(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "PATCH /api/v1/jobs/job_1":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["name"] != "renamed" {
				t.Errorf("unexpected patch: %+v", body)
			}
			_, _ = w.Write([]byte(`{"id":"job_1","name":"renamed","state":"active","schedule":{"expr":"0 10 * * *","timezone":"UTC"}}`))
		case "DELETE /api/v1/jobs/job_1":
			w.WriteHeader(204)
		case "POST /api/v1/jobs/job_1/test", "POST /api/v1/jobs/test":
			_, _ = w.Write([]byte(`{"outcome":"success","status_code":200,"duration_ms":42,"error":""}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("CRONPAD_URL", server.URL)
	t.Setenv("CRONPAD_API_KEY", "cp_test")

	run := func(stdin string, args ...string) (string, error) {
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		if stdin != "" {
			cmd.SetIn(strings.NewReader(stdin))
		}
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run("", "jobs", "update", "job_1", "--name", "renamed", "--schedule", "0 10 * * *")
	if err != nil || !strings.Contains(out, "renamed") {
		t.Fatalf("update: %v %q", err, out)
	}
	if _, err := run("", "jobs", "update", "job_1"); err == nil {
		t.Fatal("expected error for empty update")
	}
	out, err = run("", "jobs", "test", "job_1")
	if err != nil || !strings.Contains(out, "success") || !strings.Contains(out, "42ms") {
		t.Fatalf("test saved: %v %q", err, out)
	}
	out, err = run(`{"name":"tmp","schedule":{"expr":"every hour"},"sink":{"kind":"webhook","config":{"url":"https://example.com"}}}`, "jobs", "test", "-f", "-", "--json")
	if err != nil || !strings.Contains(out, `"outcome":"success"`) {
		t.Fatalf("test unsaved: %v %q", err, out)
	}
	if _, err := run("", "jobs", "test"); err == nil {
		t.Fatal("expected error when neither id nor -f passed")
	}
	out, err = run("", "jobs", "delete", "job_1")
	if err != nil || strings.TrimSpace(out) != "deleted job_1" {
		t.Fatalf("delete: %v %q", err, out)
	}
	if len(seen) != 4 {
		t.Fatalf("unexpected requests: %v", seen)
	}
}

func TestCLIRunsSecretsAndStats(t *testing.T) {
	var savedSecret string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/runs":
			_, _ = w.Write([]byte(`{"data":[{"id":"run_1","status":"failed","trigger":"schedule","scheduled_at":"2026-10-17T09:00:00Z"}],"next_cursor":null}`))
		case "GET /api/v1/runs/run_1":
			_, _ = w.Write([]byte(`{"id":"run_1","status":"failed","trigger":"schedule","scheduled_at":"2026-10-17T09:00:00Z","attempts":[{"attempt":1,"outcome":"retryable","status_code":503,"duration_ms":120,"error":"service unavailable"}]}`))
		case "POST /api/v1/runs/run_1/retry":
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"id":"run_2","status":"deferred","trigger":"retry_manual","scheduled_at":"2026-10-17T09:00:00Z"}`))
		case "GET /api/v1/secrets":
			_, _ = w.Write([]byte(`{"data":[{"name":"API_TOKEN","created_at":"2026-10-17T09:00:00Z","updated_at":"2026-10-17T09:00:00Z"}],"next_cursor":null}`))
		case "PUT /api/v1/secrets/API_TOKEN":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			savedSecret = body["value"]
			w.WriteHeader(204)
		case "DELETE /api/v1/secrets/API_TOKEN":
			w.WriteHeader(204)
		case "GET /api/v1/stats/overview":
			_, _ = w.Write([]byte(`{"window":"7d","jobs":{"active":3,"paused":1,"disabled":0,"completed":0},"runs":{"total":100,"succeeded":99,"failed":1,"skipped":0},"start_lag_ms":{"p50":12,"p95":35,"p99":50}}`))
		case "GET /api/v1/jobs/job_1":
			_, _ = w.Write([]byte(`{"id":"job_1","stats_24h":{"runs":24,"succeeded":24,"failed":0,"sla_breached":0,"p95_start_lag_ms":15}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("CRONPAD_URL", server.URL)
	t.Setenv("CRONPAD_API_KEY", "cp_test")

	run := func(stdin string, args ...string) (string, error) {
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		if stdin != "" {
			cmd.SetIn(strings.NewReader(stdin))
		}
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run("", "runs", "list", "--status", "failed")
	if err != nil || !strings.Contains(out, "run_1") {
		t.Fatalf("runs list: %v %q", err, out)
	}
	out, err = run("", "runs", "get", "run_1")
	if err != nil || !strings.Contains(out, "Attempts:") || !strings.Contains(out, "503") {
		t.Fatalf("runs get: %v %q", err, out)
	}
	out, err = run("", "runs", "retry", "run_1")
	if err != nil || !strings.Contains(out, "run_2") || !strings.Contains(out, "retry_manual") {
		t.Fatalf("runs retry: %v %q", err, out)
	}
	out, err = run("", "secrets", "list")
	if err != nil || !strings.Contains(out, "API_TOKEN") {
		t.Fatalf("secrets list: %v %q", err, out)
	}
	out, err = run("super-secret\n", "secrets", "set", "API_TOKEN", "--value-stdin")
	if err != nil || savedSecret != "super-secret" || !strings.Contains(out, "saved API_TOKEN") {
		t.Fatalf("secrets set: %v %q %q", err, savedSecret, out)
	}
	if _, err := run("", "secrets", "set", "API_TOKEN"); err == nil {
		t.Fatal("expected error when neither --value nor --value-stdin passed")
	}
	out, err = run("", "secrets", "delete", "API_TOKEN")
	if err != nil || strings.TrimSpace(out) != "deleted API_TOKEN" {
		t.Fatalf("secrets delete: %v %q", err, out)
	}
	out, err = run("", "stats", "--window", "7d")
	if err != nil || !strings.Contains(out, "p95=35ms") || !strings.Contains(out, "total=100") {
		t.Fatalf("stats overview: %v %q", err, out)
	}
	out, err = run("", "stats", "job_1")
	if err != nil || !strings.Contains(out, "job_1") || !strings.Contains(out, "15ms") {
		t.Fatalf("stats job: %v %q", err, out)
	}
	if _, err := run("", "stats", "job_1", "--window", "7d"); err == nil {
		t.Fatal("expected error when combining job_id with --window")
	}
}
