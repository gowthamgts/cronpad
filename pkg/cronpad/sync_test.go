package cronpad

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobsExportYAMLAndJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"job_2","name":"zeta","state":"paused","description":"nightly","tags":["ops"],"schedule":{"expr":"0 2 * * *","timezone":"UTC"},"sink":{"kind":"webhook","config":{"url":"https://example.com/z"}},"timeout":"30s"}],"next_cursor":"job_2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"job_1","name":"alpha","state":"active","schedule":{"expr":"every hour","timezone":"Asia/Kolkata"},"sink":{"kind":"webhook","config":{"url":"https://example.com/a"}}}],"next_cursor":null}`))
	}))
	defer server.Close()
	t.Setenv("CRONPAD_URL", server.URL)
	t.Setenv("CRONPAD_API_KEY", "cp_test")

	cmd := command()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"jobs", "export"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	yamlOut := out.String()
	// Deterministic name sorting: alpha appears before zeta; paused state preserved; server IDs stripped.
	if !strings.Contains(yamlOut, "version: 1") || strings.Index(yamlOut, "name: alpha") > strings.Index(yamlOut, "name: zeta") {
		t.Fatalf("unexpected export:\n%s", yamlOut)
	}
	if !strings.Contains(yamlOut, "state: paused") || strings.Contains(yamlOut, "job_1") {
		t.Fatalf("unexpected export metadata:\n%s", yamlOut)
	}
}

func TestJobsSyncDryRunApplyAndPrune(t *testing.T) {
	var ops []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ops = append(ops, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/jobs":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"job_keep","name":"unchanged-job","state":"active","schedule":{"expr":"0 9 * * *","timezone":"UTC"},"sink":{"kind":"webhook","config":{"url":"https://example.com/keep","method":"POST"}}},
				{"id":"job_upd","name":"updated-job","state":"active","schedule":{"expr":"0 8 * * *","timezone":"UTC"},"sink":{"kind":"webhook","config":{"url":"https://example.com/old"}}},
				{"id":"job_extra","name":"stale-job","state":"active","schedule":{"expr":"0 1 * * *","timezone":"UTC"},"sink":{"kind":"webhook","config":{"url":"https://example.com/stale"}}}
			],"next_cursor":null}`))
		case "POST /api/v1/jobs":
			_, _ = w.Write([]byte(`{"id":"job_new","name":"new-job","state":"active"}`))
		case "POST /api/v1/jobs/job_new/pause", "PATCH /api/v1/jobs/job_upd", "POST /api/v1/jobs/job_upd/pause":
			_, _ = w.Write([]byte(`{"id":"ok"}`))
		case "DELETE /api/v1/jobs/job_extra":
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("CRONPAD_URL", server.URL)
	t.Setenv("CRONPAD_API_KEY", "cp_test")

	specPath := filepath.Join(t.TempDir(), "cronpad.yaml")
	spec := `version: 1
jobs:
  - name: unchanged-job
    schedule:
      expr: "0 9 * * *"
      timezone: UTC
    sink:
      kind: webhook
      config:
        url: https://example.com/keep
  - name: updated-job
    state: paused
    schedule:
      expr: "0 10 * * *"
      timezone: UTC
    sink:
      kind: webhook
      config:
        url: https://example.com/old
  - name: new-job
    state: paused
    schedule:
      expr: every 5 minutes
      timezone: UTC
    sink:
      kind: webhook
      config:
        url: https://example.com/new
`
	if err := os.WriteFile(specPath, []byte(spec), 0600); err != nil {
		t.Fatal(err)
	}

	// Dry run must only read, never mutate.
	cmd := command()
	var dryOut bytes.Buffer
	cmd.SetOut(&dryOut)
	cmd.SetArgs([]string{"jobs", "sync", "-f", specPath, "--dry-run", "--prune"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || !strings.Contains(dryOut.String(), "Plan: 1 create, 1 update, 1 delete, 1 unchanged") {
		t.Fatalf("dry-run: ops=%v out=\n%s", ops, dryOut.String())
	}

	// Real apply with prune + JSON output.
	ops = nil
	cmd = command()
	var applyOut bytes.Buffer
	cmd.SetOut(&applyOut)
	cmd.SetArgs([]string{"jobs", "sync", "-f", specPath, "--prune", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		DryRun  bool           `json:"dry_run"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(applyOut.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.DryRun || report.Summary["create"] != 1 || report.Summary["update"] != 1 || report.Summary["delete"] != 1 || report.Summary["unchanged"] != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
	wantOps := []string{
		"GET /api/v1/jobs",
		"PATCH /api/v1/jobs/job_upd",
		"POST /api/v1/jobs/job_upd/pause",
		"POST /api/v1/jobs",
		"POST /api/v1/jobs/job_new/pause",
		"DELETE /api/v1/jobs/job_extra",
	}
	if strings.Join(ops, ",") != strings.Join(wantOps, ",") {
		t.Fatalf("ops mismatch:\ngot:  %v\nwant: %v", ops, wantOps)
	}
}

func TestJobsImportCrontab(t *testing.T) {
	crontab := `# Global header

CRON_TZ=America/New_York
APP_ENV=production
MAILTO=ops@example.com

# Nightly database backup
0 2 * * * /usr/local/bin/backup.sh --full
@hourly /usr/local/bin/backup.sh --inc
@reboot /usr/local/bin/warm-cache.sh
`
	cmd := command()
	var out, errBuf bytes.Buffer
	cmd.SetIn(strings.NewReader(crontab))
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"jobs", "import", "crontab", "--format", "json", "--tag", "imported,ops"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBuf.String(), "@reboot") {
		t.Fatalf("expected @reboot warning, got %q", errBuf.String())
	}
	var spec SpecFile
	if err := json.Unmarshal(out.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Version != 1 || len(spec.Jobs) != 2 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	j0, j1 := spec.Jobs[0], spec.Jobs[1]
	if j0.Name != "backup-sh" || j1.Name != "backup-sh-2" {
		t.Fatalf("unexpected names: %q, %q", j0.Name, j1.Name)
	}
	if j0.Description != "Nightly database backup" || j0.Schedule.Timezone != "America/New_York" || j0.Schedule.Expr != "0 2 * * *" {
		t.Fatalf("unexpected job 0: %+v", j0)
	}
	if j1.Schedule.Expr != "0 * * * *" || len(j1.Tags) != 2 {
		t.Fatalf("unexpected job 1: %+v", j1)
	}
	envMap, _ := j0.Sink.Config["env"].(map[string]any)
	if envMap["APP_ENV"] != "production" || envMap["MAILTO"] != nil {
		t.Fatalf("unexpected env: %+v", envMap)
	}
}
