package cronpad

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// SpecFile is the declarative jobs-as-code format used by `jobs export`, `jobs sync`,
// and `jobs import crontab`.
type SpecFile struct {
	Version int       `json:"version" yaml:"version"`
	Jobs    []JobSpec `json:"jobs" yaml:"jobs"`
}

// JobSpec describes a single managed job without server-assigned IDs or timestamps.
type JobSpec struct {
	Name                 string         `json:"name" yaml:"name"`
	Description          string         `json:"description,omitempty" yaml:"description,omitempty"`
	Tags                 []string       `json:"tags,omitempty" yaml:"tags,omitempty"`
	State                string         `json:"state,omitempty" yaml:"state,omitempty"`
	Schedule             ScheduleSpec   `json:"schedule" yaml:"schedule"`
	Sink                 SinkSpec       `json:"sink" yaml:"sink"`
	Retry                map[string]any `json:"retry,omitempty" yaml:"retry,omitempty"`
	Timeout              string         `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	SLAThreshold         string         `json:"sla_threshold,omitempty" yaml:"sla_threshold,omitempty"`
	MisfirePolicy        string         `json:"misfire_policy,omitempty" yaml:"misfire_policy,omitempty"`
	OverlapPolicy        string         `json:"overlap_policy,omitempty" yaml:"overlap_policy,omitempty"`
	AutoDisableThreshold *int64         `json:"auto_disable_threshold,omitempty" yaml:"auto_disable_threshold,omitempty"`
}

type ScheduleSpec struct {
	Expr     string `json:"expr" yaml:"expr"`
	Kind     string `json:"kind,omitempty" yaml:"kind,omitempty"`
	Timezone string `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	StartsAt string `json:"starts_at,omitempty" yaml:"starts_at,omitempty"`
	EndsAt   string `json:"ends_at,omitempty" yaml:"ends_at,omitempty"`
	Count    *int   `json:"count,omitempty" yaml:"count,omitempty"`
}

type SinkSpec struct {
	Kind   string         `json:"kind" yaml:"kind"`
	Config map[string]any `json:"config" yaml:"config"`
}

type remoteJob struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	Description          string         `json:"description"`
	Tags                 []string       `json:"tags"`
	State                string         `json:"state"`
	Schedule             ScheduleSpec   `json:"schedule"`
	Sink                 SinkSpec       `json:"sink"`
	Retry                map[string]any `json:"retry"`
	Timeout              string         `json:"timeout"`
	SLAThreshold         *string        `json:"sla_threshold"`
	MisfirePolicy        string         `json:"misfire_policy"`
	OverlapPolicy        string         `json:"overlap_policy"`
	AutoDisableThreshold *int64         `json:"auto_disable_threshold"`
}

func (r remoteJob) toSpec() JobSpec {
	spec := JobSpec{
		Name:                 r.Name,
		Description:          r.Description,
		Tags:                 r.Tags,
		Schedule:             r.Schedule,
		Sink:                 r.Sink,
		Retry:                r.Retry,
		Timeout:              r.Timeout,
		MisfirePolicy:        r.MisfirePolicy,
		OverlapPolicy:        r.OverlapPolicy,
		AutoDisableThreshold: r.AutoDisableThreshold,
	}
	if r.State == "paused" {
		spec.State = "paused"
	}
	if r.SLAThreshold != nil {
		spec.SLAThreshold = *r.SLAThreshold
	}
	return spec
}

func (s JobSpec) apiPayload() map[string]any {
	sc := map[string]any{"expr": s.Schedule.Expr}
	if s.Schedule.Kind != "" {
		sc["kind"] = s.Schedule.Kind
	}
	if s.Schedule.Timezone != "" {
		sc["timezone"] = s.Schedule.Timezone
	}
	if s.Schedule.StartsAt != "" {
		sc["starts_at"] = s.Schedule.StartsAt
	}
	if s.Schedule.EndsAt != "" {
		sc["ends_at"] = s.Schedule.EndsAt
	}
	if s.Schedule.Count != nil {
		sc["count"] = *s.Schedule.Count
	}
	body := map[string]any{
		"name":     s.Name,
		"schedule": sc,
		"sink":     map[string]any{"kind": s.Sink.Kind, "config": s.Sink.Config},
	}
	if s.Description != "" {
		body["description"] = s.Description
	}
	if len(s.Tags) > 0 {
		body["tags"] = s.Tags
	}
	if len(s.Retry) > 0 {
		body["retry"] = s.Retry
	}
	if s.Timeout != "" {
		body["timeout"] = s.Timeout
	}
	if s.SLAThreshold != "" {
		body["sla_threshold"] = s.SLAThreshold
	}
	if s.MisfirePolicy != "" {
		body["misfire_policy"] = s.MisfirePolicy
	}
	if s.OverlapPolicy != "" {
		body["overlap_policy"] = s.OverlapPolicy
	}
	if s.AutoDisableThreshold != nil {
		body["auto_disable_threshold"] = *s.AutoDisableThreshold
	}
	return body
}

func (o *clientOptions) listAllJobs(cmd *cobra.Command, state, tag, query string) ([]remoteJob, error) {
	var all []remoteJob
	cursor := ""
	for {
		q := url.Values{}
		q.Set("limit", "200")
		if state != "" {
			q.Set("state", state)
		}
		if tag != "" {
			q.Set("tag", tag)
		}
		if query != "" {
			q.Set("q", query)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		data, err := o.request(cmd, "GET", "/jobs?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data       []remoteJob `json:"data"`
			NextCursor *string     `json:"next_cursor"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("decode jobs: %w", err)
		}
		all = append(all, page.Data...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		cursor = *page.NextCursor
	}
	return all, nil
}

func writeSpecFile(cmd *cobra.Command, spec SpecFile, format, outPath string) error {
	var data []byte
	var err error
	switch strings.ToLower(format) {
	case "", "yaml", "yml":
		data, err = yaml.Marshal(spec)
	case "json":
		data, err = json.MarshalIndent(spec, "", "  ")
		if err == nil {
			data = append(data, '\n')
		}
	default:
		return fmt.Errorf("format must be yaml or json")
	}
	if err != nil {
		return fmt.Errorf("encode spec: %w", err)
	}
	if outPath == "" || outPath == "-" {
		_, err = cmd.OutOrStdout().Write(data)
		return err
	}
	return os.WriteFile(outPath, data, 0600)
}

func readSpecFile(cmd *cobra.Command, file string) (SpecFile, error) {
	var raw []byte
	var err error
	if file == "-" {
		raw, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), (4<<20)+1))
	} else {
		raw, err = os.ReadFile(file)
	}
	if err != nil {
		return SpecFile{}, fmt.Errorf("read spec: %w", err)
	}
	if len(raw) > 4<<20 {
		return SpecFile{}, fmt.Errorf("spec file exceeds 4 MiB")
	}
	// yaml.v3 parses both YAML and JSON cleanly; normalize through JSON so number types match API responses.
	var anyDoc any
	if err := yaml.Unmarshal(raw, &anyDoc); err != nil {
		return SpecFile{}, fmt.Errorf("parse spec: %w", err)
	}
	encoded, err := json.Marshal(anyDoc)
	if err != nil {
		return SpecFile{}, fmt.Errorf("normalize spec: %w", err)
	}
	var spec SpecFile
	if err := json.Unmarshal(encoded, &spec); err != nil {
		return SpecFile{}, fmt.Errorf("decode spec: %w", err)
	}
	if spec.Version != 1 {
		return SpecFile{}, fmt.Errorf("unsupported spec version %d (expected 1)", spec.Version)
	}
	seen := map[string]bool{}
	for i, j := range spec.Jobs {
		if strings.TrimSpace(j.Name) == "" {
			return SpecFile{}, fmt.Errorf("jobs[%d]: name is required", i)
		}
		if seen[j.Name] {
			return SpecFile{}, fmt.Errorf("duplicate job name %q in spec", j.Name)
		}
		seen[j.Name] = true
		if j.State != "" && j.State != "active" && j.State != "paused" {
			return SpecFile{}, fmt.Errorf("job %q: state must be active or paused", j.Name)
		}
		if strings.TrimSpace(j.Schedule.Expr) == "" {
			return SpecFile{}, fmt.Errorf("job %q: schedule.expr is required", j.Name)
		}
		if j.Sink.Kind == "" || len(j.Sink.Config) == 0 {
			return SpecFile{}, fmt.Errorf("job %q: sink.kind and sink.config are required", j.Name)
		}
	}
	return spec, nil
}

func canonicalEqual(a, b any) bool {
	ab, ea := json.Marshal(a)
	bb, eb := json.Marshal(b)
	if ea != nil || eb != nil {
		return false
	}
	var av, bv any
	if json.Unmarshal(ab, &av) != nil || json.Unmarshal(bb, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

// specDiffers compares only fields explicitly configured in want against the current remote job.
func specDiffers(want JobSpec, cur remoteJob) bool {
	if want.Description != "" && want.Description != cur.Description {
		return true
	}
	if want.Tags != nil {
		wTags := slices.Clone(want.Tags)
		cTags := slices.Clone(cur.Tags)
		slices.Sort(wTags)
		slices.Sort(cTags)
		if !slices.Equal(wTags, cTags) {
			return true
		}
	}
	if want.Schedule.Expr != cur.Schedule.Expr {
		return true
	}
	if want.Schedule.Kind != "" && want.Schedule.Kind != "auto" && want.Schedule.Kind != cur.Schedule.Kind {
		return true
	}
	if want.Schedule.Timezone != "" && want.Schedule.Timezone != cur.Schedule.Timezone {
		return true
	}
	if want.Schedule.StartsAt != "" && want.Schedule.StartsAt != cur.Schedule.StartsAt {
		return true
	}
	if want.Schedule.EndsAt != "" && want.Schedule.EndsAt != cur.Schedule.EndsAt {
		return true
	}
	if want.Schedule.Count != nil && (cur.Schedule.Count == nil || *want.Schedule.Count != *cur.Schedule.Count) {
		return true
	}
	if want.Sink.Kind != cur.Sink.Kind {
		return true
	}
	for k, v := range want.Sink.Config {
		if !canonicalEqual(v, cur.Sink.Config[k]) {
			return true
		}
	}
	for k, v := range want.Retry {
		if !canonicalEqual(v, cur.Retry[k]) {
			return true
		}
	}
	if want.Timeout != "" && want.Timeout != cur.Timeout {
		return true
	}
	if want.SLAThreshold != "" && (cur.SLAThreshold == nil || want.SLAThreshold != *cur.SLAThreshold) {
		return true
	}
	if want.MisfirePolicy != "" && want.MisfirePolicy != cur.MisfirePolicy {
		return true
	}
	if want.OverlapPolicy != "" && want.OverlapPolicy != cur.OverlapPolicy {
		return true
	}
	if want.AutoDisableThreshold != nil && (cur.AutoDisableThreshold == nil || *want.AutoDisableThreshold != *cur.AutoDisableThreshold) {
		return true
	}
	return false
}

func exportCommand(o *clientOptions) *cobra.Command {
	var format, state, tag, query, output string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export workspace jobs to declarative YAML or JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			remote, err := o.listAllJobs(cmd, state, tag, query)
			if err != nil {
				return err
			}
			specs := make([]JobSpec, 0, len(remote))
			for _, j := range remote {
				specs = append(specs, j.toSpec())
			}
			slices.SortFunc(specs, func(a, b JobSpec) int { return strings.Compare(a.Name, b.Name) })
			f := format
			if o.asJSON && !cmd.Flags().Changed("format") {
				f = "json"
			}
			return writeSpecFile(cmd, SpecFile{Version: 1, Jobs: specs}, f, output)
		},
	}
	cmd.Flags().StringVar(&format, "format", "yaml", "output format: yaml or json")
	cmd.Flags().StringVar(&state, "state", "", "filter job state")
	cmd.Flags().StringVar(&tag, "tag", "", "filter tag")
	cmd.Flags().StringVar(&query, "query", "", "search job names")
	cmd.Flags().StringVarP(&output, "output", "o", "", "output file path (default stdout)")
	return cmd
}

type syncAction struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	ID     string `json:"id,omitempty"`
}

func syncCommand(o *clientOptions) *cobra.Command {
	var file string
	var dryRun, prune bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Reconcile workspace jobs from a declarative YAML or JSON file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return fmt.Errorf("-f is required")
			}
			spec, err := readSpecFile(cmd, file)
			if err != nil {
				return err
			}
			remote, err := o.listAllJobs(cmd, "", "", "")
			if err != nil {
				return err
			}
			byName := make(map[string]remoteJob, len(remote))
			for _, j := range remote {
				if _, dup := byName[j.Name]; dup {
					return fmt.Errorf("workspace has multiple jobs named %q; rename duplicates before syncing", j.Name)
				}
				byName[j.Name] = j
			}

			var actions []syncAction
			var created, updated, deleted, unchanged int
			desiredNames := make(map[string]bool, len(spec.Jobs))

			for _, want := range spec.Jobs {
				desiredNames[want.Name] = true
				desiredState := want.State
				if desiredState == "" {
					desiredState = "active"
				}
				cur, exists := byName[want.Name]
				if !exists {
					created++
					act := syncAction{Action: "create", Name: want.Name}
					if !dryRun {
						body, _ := json.Marshal(want.apiPayload())
						data, err := o.request(cmd, "POST", "/jobs", body)
						if err != nil {
							return fmt.Errorf("create %q: %w", want.Name, err)
						}
						var createdJob struct {
							ID string `json:"id"`
						}
						_ = json.Unmarshal(data, &createdJob)
						act.ID = createdJob.ID
						if desiredState == "paused" && createdJob.ID != "" {
							if _, err := o.request(cmd, "POST", "/jobs/"+url.PathEscape(createdJob.ID)+"/pause", nil); err != nil {
								return fmt.Errorf("pause %q: %w", want.Name, err)
							}
						}
					}
					actions = append(actions, act)
					continue
				}

				configChanged := specDiffers(want, cur)
				stateChanged := desiredState != cur.State && (cur.State == "active" || cur.State == "paused" || (cur.State == "disabled" && desiredState == "active"))
				if !configChanged && !stateChanged {
					unchanged++
					actions = append(actions, syncAction{Action: "unchanged", Name: want.Name, ID: cur.ID})
					continue
				}
				updated++
				act := syncAction{Action: "update", Name: want.Name, ID: cur.ID}
				if !dryRun {
					if configChanged {
						body, _ := json.Marshal(want.apiPayload())
						if _, err := o.request(cmd, "PATCH", "/jobs/"+url.PathEscape(cur.ID), body); err != nil {
							return fmt.Errorf("update %q: %w", want.Name, err)
						}
					}
					if stateChanged {
						verb := "resume"
						switch {
						case desiredState == "paused":
							verb = "pause"
						case cur.State == "disabled":
							verb = "enable"
						}
						if _, err := o.request(cmd, "POST", "/jobs/"+url.PathEscape(cur.ID)+"/"+verb, nil); err != nil {
							return fmt.Errorf("%s %q: %w", verb, want.Name, err)
						}
					}
				}
				actions = append(actions, act)
			}

			if prune {
				var extras []remoteJob
				for _, cur := range remote {
					if !desiredNames[cur.Name] {
						extras = append(extras, cur)
					}
				}
				slices.SortFunc(extras, func(a, b remoteJob) int { return strings.Compare(a.Name, b.Name) })
				for _, cur := range extras {
					deleted++
					actions = append(actions, syncAction{Action: "delete", Name: cur.Name, ID: cur.ID})
					if !dryRun {
						if _, err := o.request(cmd, "DELETE", "/jobs/"+url.PathEscape(cur.ID), nil); err != nil {
							return fmt.Errorf("delete %q: %w", cur.Name, err)
						}
					}
				}
			}

			if o.asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
					"dry_run": dryRun,
					"summary": map[string]int{"create": created, "update": updated, "delete": deleted, "unchanged": unchanged},
					"actions": actions,
				})
			}
			for _, a := range actions {
				prefix := "="
				switch a.Action {
				case "create":
					prefix = "+"
				case "update":
					prefix = "~"
				case "delete":
					prefix = "-"
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", prefix, a.Action, a.Name)
			}
			label := "Applied"
			if dryRun {
				label = "Plan"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: %d create, %d update, %d delete, %d unchanged\n", label, created, updated, deleted, unchanged)
			return err
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "declarative YAML or JSON file, or - for stdin")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show planned changes without applying them")
	cmd.Flags().BoolVar(&prune, "prune", false, "delete workspace jobs not listed in the file")
	return cmd
}

var cronMacros = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var skipCronEnv = map[string]bool{
	"CRON_TZ": true,
	"TZ":      true,
	"SHELL":   true,
	"PATH":    true,
	"HOME":    true,
	"MAILTO":  true,
}

func importCommand() *cobra.Command {
	imp := &cobra.Command{Use: "import", Short: "Convert external schedules into cronpad declarative format"}
	var tz, format, output string
	var tags []string
	crontab := &cobra.Command{
		Use:   "crontab [file|-]",
		Short: "Convert a crontab file to cronpad YAML/JSON (offline)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := cmd.InOrStdin()
			if len(args) == 1 && args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return fmt.Errorf("open crontab: %w", err)
				}
				defer func() { _ = f.Close() }()
				r = f
			}
			spec, warnings, err := parseCrontab(r, tz, tags)
			if err != nil {
				return err
			}
			for _, w := range warnings {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
			}
			return writeSpecFile(cmd, spec, format, output)
		},
	}
	crontab.Flags().StringVar(&tz, "tz", "UTC", "default IANA timezone when crontab sets neither CRON_TZ nor TZ")
	crontab.Flags().StringVar(&format, "format", "yaml", "output format: yaml or json")
	crontab.Flags().StringVarP(&output, "output", "o", "", "output file path (default stdout)")
	crontab.Flags().StringSliceVar(&tags, "tag", nil, "repeat or comma-separate tags to attach to imported jobs")
	imp.AddCommand(crontab)
	return imp
}

func parseCrontab(r io.Reader, defaultTZ string, tags []string) (SpecFile, []string, error) {
	scanner := bufio.NewScanner(io.LimitReader(r, 4<<20))
	tz := defaultTZ
	if tz == "" {
		tz = "UTC"
	}
	env := map[string]string{}
	usedNames := map[string]int{}
	var jobs []JobSpec
	var warnings []string
	var lastComment string
	lineNo := 0

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			lastComment = ""
			continue
		}
		if strings.HasPrefix(line, "#") {
			lastComment = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			continue
		}
		// Environment assignment: KEY=VALUE (with no whitespace before '=').
		if eq := strings.IndexByte(line, '='); eq > 0 && !strings.ContainsAny(line[:eq], " \t") {
			key := strings.TrimSpace(line[:eq])
			val := strings.TrimSpace(line[eq+1:])
			val = strings.Trim(val, `"'`)
			if key == "CRON_TZ" || key == "TZ" {
				if val != "" {
					tz = val
				}
			} else if !skipCronEnv[key] {
				env[key] = val
			}
			lastComment = ""
			continue
		}

		var expr, command string
		if strings.HasPrefix(line, "@") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return SpecFile{}, nil, fmt.Errorf("line %d: missing command after %s", lineNo, fields[0])
			}
			macro := strings.ToLower(fields[0])
			if macro == "@reboot" {
				warnings = append(warnings, fmt.Sprintf("line %d: skipping @reboot entry (cronpad schedules by time, not host boot)", lineNo))
				lastComment = ""
				continue
			}
			mapped, ok := cronMacros[macro]
			if !ok {
				return SpecFile{}, nil, fmt.Errorf("line %d: unsupported macro %q", lineNo, fields[0])
			}
			expr = mapped
			command = strings.TrimSpace(line[len(fields[0]):])
		} else {
			// Five whitespace-separated cron fields followed by the shell command.
			fields, rest, ok := splitCronLine(line)
			if !ok {
				return SpecFile{}, nil, fmt.Errorf("line %d: expected 5 schedule fields and a command", lineNo)
			}
			expr = strings.Join(fields, " ")
			command = rest
		}

		name := uniqueCronName(command, usedNames)
		cfg := map[string]any{"command": command, "shell": true}
		if len(env) > 0 {
			cfg["env"] = maps.Clone(env)
		}
		job := JobSpec{
			Name:        name,
			Description: lastComment,
			Tags:        slices.Clone(tags),
			Schedule:    ScheduleSpec{Expr: expr, Timezone: tz},
			Sink:        SinkSpec{Kind: "command", Config: cfg},
		}
		jobs = append(jobs, job)
		lastComment = ""
	}
	if err := scanner.Err(); err != nil {
		return SpecFile{}, nil, fmt.Errorf("read crontab: %w", err)
	}
	return SpecFile{Version: 1, Jobs: jobs}, warnings, nil
}

func splitCronLine(line string) ([]string, string, bool) {
	fields := make([]string, 0, 5)
	i := 0
	for len(fields) < 5 {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			return nil, "", false
		}
		start := i
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		fields = append(fields, line[start:i])
	}
	rest := strings.TrimSpace(line[i:])
	if rest == "" {
		return nil, "", false
	}
	return fields, rest, true
}

func uniqueCronName(command string, used map[string]int) string {
	token := strings.Fields(command)[0]
	if idx := strings.LastIndexByte(token, '/'); idx >= 0 && idx+1 < len(token) {
		token = token[idx+1:]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(token) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "cron-job"
	}
	used[base]++
	if used[base] == 1 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, used[base])
}
