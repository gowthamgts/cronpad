package cronpad

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/gowthamgts/cronpad/internal/mcpserver"
)

type clientOptions struct {
	base, key string
	asJSON    bool
}

func (o *clientOptions) flags(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(&o.base, "url", os.Getenv("CRONPAD_URL"), "server base URL (CRONPAD_URL)")
	cmd.PersistentFlags().StringVar(&o.key, "api-key", os.Getenv("CRONPAD_API_KEY"), "API key (CRONPAD_API_KEY)")
	cmd.PersistentFlags().BoolVar(&o.asJSON, "json", false, "machine-readable JSON")
}
func (o *clientOptions) request(cmd *cobra.Command, method, path string, body []byte) ([]byte, error) {
	if o.key == "" {
		return nil, fmt.Errorf("set CRONPAD_API_KEY or --api-key")
	}
	endpoint, err := mcpserver.Endpoint(o.base, "/api/v1"+path)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(cmd.Context(), method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := mcpserver.HTTPClient(o.key)
	client.Timeout = 30 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("API request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("API response: %w", err)
	}
	if resp.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code, Message string
				Fields        map[string]string
			}
		}
		if json.Unmarshal(data, &envelope) == nil && envelope.Error.Code != "" {
			fields, _ := json.Marshal(envelope.Error.Fields)
			if len(envelope.Error.Fields) > 0 {
				return nil, fmt.Errorf("%s: %s (%s)", envelope.Error.Code, envelope.Error.Message, fields)
			}
			return nil, fmt.Errorf("%s: %s", envelope.Error.Code, envelope.Error.Message)
		}
		return nil, fmt.Errorf("API returned HTTP %d", resp.StatusCode)
	}
	return data, nil
}
func sanitizeField(v any) string {
	if v == nil {
		return "-"
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 127 {
			return ' '
		}
		return r
	}, fmt.Sprint(v))
}

func readJSONObject(cmd *cobra.Command, file string) ([]byte, error) {
	var body []byte
	var err error
	if file == "-" {
		body, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), (1<<20)+1))
	} else {
		body, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, fmt.Errorf("read job: %w", err)
	}
	var obj map[string]any
	if len(body) > 1<<20 || json.Unmarshal(body, &obj) != nil || obj == nil {
		return nil, fmt.Errorf("job file must contain a JSON object of at most 1 MiB")
	}
	return body, nil
}

func (o *clientOptions) output(cmd *cobra.Command, data []byte, runs bool) error {
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte(`{"ok":true}`)
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("invalid API JSON: %w", err)
	}
	if o.asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
	}
	var rows []any
	object, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("unexpected API response")
	}
	if list, ok := object["data"].([]any); ok {
		rows = list
	} else if _, ok := object["id"]; ok {
		rows = []any{object}
	} else if id, ok := object["run_id"].(string); ok {
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(w, "RUN ID\n%s\n", id)
		return w.Flush()
	} else {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	if runs {
		_, _ = fmt.Fprintln(w, "ID\tSTATUS\tTRIGGER\tSCHEDULED AT")
	} else {
		_, _ = fmt.Fprintln(w, "ID\tNAME\tSTATE\tSCHEDULE\tTIMEZONE")
	}
	for _, row := range rows {
		r, ok := row.(map[string]any)
		if !ok {
			continue
		}
		if runs {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", sanitizeField(r["id"]), sanitizeField(r["status"]), sanitizeField(r["trigger"]), sanitizeField(r["scheduled_at"]))
		} else {
			sc, _ := r["schedule"].(map[string]any)
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", sanitizeField(r["id"]), sanitizeField(r["name"]), sanitizeField(r["state"]), sanitizeField(sc["expr"]), sanitizeField(sc["timezone"]))
		}
	}
	if cursor, ok := object["next_cursor"].(string); ok && cursor != "" {
		_, _ = fmt.Fprintf(w, "Next cursor: %s\n", sanitizeField(cursor))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if next, ok := object["next_runs"].([]any); ok {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Next runs:")
		for _, value := range next {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), " "+sanitizeField(value))
		}
	}
	return nil
}
func jobsCommand() *cobra.Command {
	o := &clientOptions{}
	jobs := &cobra.Command{Use: "jobs", Short: "Manage jobs through the API"}
	o.flags(jobs)
	var state, tag, query, cursor string
	var limit int
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q := url.Values{}
		for k, v := range map[string]string{"state": state, "tag": tag, "q": query, "cursor": cursor} {
			if v != "" {
				q.Set(k, v)
			}
		}
		q.Set("limit", fmt.Sprint(limit))
		data, err := o.request(cmd, "GET", "/jobs?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		return o.output(cmd, data, false)
	}}
	list.Flags().StringVar(&state, "state", "", "filter state")
	list.Flags().StringVar(&tag, "tag", "", "filter tag")
	list.Flags().StringVar(&query, "query", "", "search names")
	list.Flags().StringVar(&cursor, "cursor", "", "pagination cursor")
	list.Flags().IntVar(&limit, "limit", 50, "page size, 1–200")
	jobs.AddCommand(list)
	for _, action := range []string{"get", "pause", "resume", "enable", "trigger", "runs"} {
		var status string
		var count int
		cmd := &cobra.Command{Use: action + " <id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			if strings.ContainsAny(args[0], "/?#") {
				return fmt.Errorf("invalid job ID")
			}
			method, path := "GET", "/jobs/"+url.PathEscape(args[0])
			if action != "get" {
				path += "/" + action
				if action != "runs" {
					method = "POST"
				} else {
					q := url.Values{}
					if status != "" {
						q.Set("status", status)
					}
					q.Set("limit", fmt.Sprint(count))
					path += "?" + q.Encode()
				}
			}
			data, err := o.request(cmd, method, path, nil)
			if err != nil {
				return err
			}
			return o.output(cmd, data, action == "runs")
		}}
		if action == "runs" {
			cmd.Flags().StringVar(&status, "status", "", "filter run status")
			cmd.Flags().IntVar(&count, "limit", 50, "page size")
		}
		jobs.AddCommand(cmd)
	}
	var name, expr, tz, hook, executable, file string
	var args, tags []string
	var retries int
	create := &cobra.Command{Use: "create", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		var body []byte
		if file != "" {
			for _, flag := range []string{"name", "schedule", "tz", "url", "command", "arg", "retries", "tag"} {
				if cmd.Flags().Changed(flag) {
					return fmt.Errorf("-f cannot be combined with --%s", flag)
				}
			}
			var err error
			body, err = readJSONObject(cmd, file)
			if err != nil {
				return err
			}
		} else {
			if name == "" || expr == "" {
				return fmt.Errorf("--name and --schedule are required")
			}
			if (hook == "") == (executable == "") {
				return fmt.Errorf("choose exactly one of --url (webhook) or --command")
			}
			if executable == "" && len(args) > 0 {
				return fmt.Errorf("--arg requires --command")
			}
			config := map[string]any{"url": hook}
			kind := "webhook"
			if executable != "" {
				kind = "command"
				config = map[string]any{"command": executable, "args": args}
			}
			job := map[string]any{"name": name, "schedule": map[string]any{"expr": expr, "timezone": tz}, "sink": map[string]any{"kind": kind, "config": config}, "tags": tags}
			if cmd.Flags().Changed("retries") {
				job["retry"] = map[string]any{"max_attempts": retries}
			}
			body, _ = json.Marshal(job)
		}
		data, err := o.request(cmd, "POST", "/jobs", body)
		if err != nil {
			return err
		}
		return o.output(cmd, data, false)
	}}
	create.Flags().StringVar(&name, "name", "", "job name")
	create.Flags().StringVar(&expr, "schedule", "", "schedule expression")
	create.Flags().StringVar(&tz, "tz", "UTC", "IANA timezone")
	create.Flags().StringVar(&hook, "url", "", "webhook destination URL")
	create.Flags().StringVar(&executable, "command", "", "command executable")
	create.Flags().StringArrayVar(&args, "arg", nil, "repeat for each command argument")
	create.Flags().StringSliceVar(&tags, "tag", []string{}, "repeat or comma-separate tags")
	create.Flags().IntVar(&retries, "retries", 3, "maximum attempts, including first attempt")
	create.Flags().StringVarP(&file, "file", "f", "", "API JSON body file, or - for stdin")
	jobs.AddCommand(create)

	var uName, uDesc, uExpr, uTZ, uHook, uExec, uFile string
	var uArgs, uTags []string
	var uRetries int
	update := &cobra.Command{Use: "update <id>", Short: "Update fields on an existing job", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/?#") {
			return fmt.Errorf("invalid job ID")
		}
		var body []byte
		if uFile != "" {
			for _, flag := range []string{"name", "description", "schedule", "tz", "url", "command", "arg", "retries", "tag"} {
				if cmd.Flags().Changed(flag) {
					return fmt.Errorf("-f cannot be combined with --%s", flag)
				}
			}
			var err error
			body, err = readJSONObject(cmd, uFile)
			if err != nil {
				return err
			}
		} else {
			patch := map[string]any{}
			if cmd.Flags().Changed("name") {
				patch["name"] = uName
			}
			if cmd.Flags().Changed("description") {
				patch["description"] = uDesc
			}
			if cmd.Flags().Changed("tag") {
				patch["tags"] = uTags
			}
			if cmd.Flags().Changed("schedule") || cmd.Flags().Changed("tz") {
				sc := map[string]any{}
				if cmd.Flags().Changed("schedule") {
					sc["expr"] = uExpr
				}
				if cmd.Flags().Changed("tz") {
					sc["timezone"] = uTZ
				}
				patch["schedule"] = sc
			}
			if cmd.Flags().Changed("url") && (cmd.Flags().Changed("command") || cmd.Flags().Changed("arg")) {
				return fmt.Errorf("choose only one of --url or --command")
			}
			if cmd.Flags().Changed("url") {
				patch["sink"] = map[string]any{"kind": "webhook", "config": map[string]any{"url": uHook}}
			} else if cmd.Flags().Changed("command") || cmd.Flags().Changed("arg") {
				if !cmd.Flags().Changed("command") {
					return fmt.Errorf("--arg requires --command")
				}
				patch["sink"] = map[string]any{"kind": "command", "config": map[string]any{"command": uExec, "args": uArgs}}
			}
			if cmd.Flags().Changed("retries") {
				patch["retry"] = map[string]any{"max_attempts": uRetries}
			}
			if len(patch) == 0 {
				return fmt.Errorf("specify at least one field to update or -f")
			}
			body, _ = json.Marshal(patch)
		}
		data, err := o.request(cmd, "PATCH", "/jobs/"+url.PathEscape(args[0]), body)
		if err != nil {
			return err
		}
		return o.output(cmd, data, false)
	}}
	update.Flags().StringVar(&uName, "name", "", "job name")
	update.Flags().StringVar(&uDesc, "description", "", "job description")
	update.Flags().StringVar(&uExpr, "schedule", "", "schedule expression")
	update.Flags().StringVar(&uTZ, "tz", "", "IANA timezone")
	update.Flags().StringVar(&uHook, "url", "", "webhook destination URL")
	update.Flags().StringVar(&uExec, "command", "", "command executable")
	update.Flags().StringArrayVar(&uArgs, "arg", nil, "repeat for each command argument")
	update.Flags().StringSliceVar(&uTags, "tag", []string{}, "repeat or comma-separate tags")
	update.Flags().IntVar(&uRetries, "retries", 3, "maximum attempts, including first attempt")
	update.Flags().StringVarP(&uFile, "file", "f", "", "API JSON patch file, or - for stdin")
	jobs.AddCommand(update)

	del := &cobra.Command{Use: "delete <id>", Short: "Delete a job", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/?#") {
			return fmt.Errorf("invalid job ID")
		}
		data, err := o.request(cmd, "DELETE", "/jobs/"+url.PathEscape(args[0]), nil)
		if err != nil {
			return err
		}
		if o.asJSON {
			return o.output(cmd, data, false)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "deleted %s\n", sanitizeField(args[0]))
		return err
	}}
	jobs.AddCommand(del)

	var testFile string
	testCmd := &cobra.Command{Use: "test [id]", Short: "Send one unrecorded test delivery for a saved or unsaved job", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if (len(args) == 0) == (testFile == "") {
			return fmt.Errorf("provide either a job ID or -f <file>")
		}
		var path string
		var body []byte
		if testFile != "" {
			var err error
			body, err = readJSONObject(cmd, testFile)
			if err != nil {
				return err
			}
			path = "/jobs/test"
		} else {
			if strings.ContainsAny(args[0], "/?#") {
				return fmt.Errorf("invalid job ID")
			}
			path = "/jobs/" + url.PathEscape(args[0]) + "/test"
		}
		data, err := o.request(cmd, "POST", path, body)
		if err != nil {
			return err
		}
		if o.asJSON {
			return o.output(cmd, data, false)
		}
		var res map[string]any
		if err := json.Unmarshal(data, &res); err != nil {
			return fmt.Errorf("invalid API JSON: %w", err)
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "OUTCOME\tSTATUS\tDURATION\tERROR")
		_, _ = fmt.Fprintf(w, "%s\t%s\t%sms\t%s\n", sanitizeField(res["outcome"]), sanitizeField(res["status_code"]), sanitizeField(res["duration_ms"]), sanitizeField(res["error"]))
		return w.Flush()
	}}
	testCmd.Flags().StringVarP(&testFile, "file", "f", "", "unsaved job JSON file, or - for stdin")
	jobs.AddCommand(testCmd)
	return jobs
}

func runsCommand() *cobra.Command {
	o := &clientOptions{}
	runs := &cobra.Command{Use: "runs", Short: "Inspect and retry job runs"}
	o.flags(runs)
	var status, cursor string
	var limit int
	list := &cobra.Command{Use: "list", Short: "List recent runs in the workspace", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q := url.Values{}
		if status != "" {
			q.Set("status", status)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		q.Set("limit", fmt.Sprint(limit))
		data, err := o.request(cmd, "GET", "/runs?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		return o.output(cmd, data, true)
	}}
	list.Flags().StringVar(&status, "status", "", "filter run status")
	list.Flags().StringVar(&cursor, "cursor", "", "pagination cursor")
	list.Flags().IntVar(&limit, "limit", 50, "page size, 1–200")
	runs.AddCommand(list)

	get := &cobra.Command{Use: "get <id>", Short: "Inspect a run and its attempts", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/?#") {
			return fmt.Errorf("invalid run ID")
		}
		data, err := o.request(cmd, "GET", "/runs/"+url.PathEscape(args[0]), nil)
		if err != nil {
			return err
		}
		if err := o.output(cmd, data, true); err != nil {
			return err
		}
		if o.asJSON {
			return nil
		}
		var obj map[string]any
		if json.Unmarshal(data, &obj) == nil {
			if attempts, ok := obj["attempts"].([]any); ok && len(attempts) > 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nAttempts:")
				w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				_, _ = fmt.Fprintln(w, "ATTEMPT\tOUTCOME\tSTATUS\tDURATION\tERROR")
				for _, item := range attempts {
					a, ok := item.(map[string]any)
					if !ok {
						continue
					}
					statusVal := a["status_code"]
					if statusVal == nil {
						statusVal = a["exit_code"]
					}
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%sms\t%s\n", sanitizeField(a["attempt"]), sanitizeField(a["outcome"]), sanitizeField(statusVal), sanitizeField(a["duration_ms"]), sanitizeField(a["error"]))
				}
				return w.Flush()
			}
		}
		return nil
	}}
	runs.AddCommand(get)

	retry := &cobra.Command{Use: "retry <id>", Short: "Retry a failed run", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/?#") {
			return fmt.Errorf("invalid run ID")
		}
		data, err := o.request(cmd, "POST", "/runs/"+url.PathEscape(args[0])+"/retry", nil)
		if err != nil {
			return err
		}
		return o.output(cmd, data, true)
	}}
	runs.AddCommand(retry)
	return runs
}

func addSecretAPICommands(parent *cobra.Command) {
	listOpts := &clientOptions{}
	var cursor string
	var limit int
	list := &cobra.Command{Use: "list", Short: "List workspace secret names", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q := url.Values{}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		q.Set("limit", fmt.Sprint(limit))
		data, err := listOpts.request(cmd, "GET", "/secrets?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if listOpts.asJSON {
			return listOpts.output(cmd, data, false)
		}
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			return fmt.Errorf("invalid API JSON: %w", err)
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "NAME\tCREATED AT\tUPDATED AT")
		if rows, ok := obj["data"].([]any); ok {
			for _, item := range rows {
				r, ok := item.(map[string]any)
				if !ok {
					continue
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", sanitizeField(r["name"]), sanitizeField(r["created_at"]), sanitizeField(r["updated_at"]))
			}
		}
		if next, ok := obj["next_cursor"].(string); ok && next != "" {
			_, _ = fmt.Fprintf(w, "Next cursor: %s\n", sanitizeField(next))
		}
		return w.Flush()
	}}
	listOpts.flags(list)
	list.Flags().StringVar(&cursor, "cursor", "", "pagination cursor")
	list.Flags().IntVar(&limit, "limit", 50, "page size, 1–200")

	setOpts := &clientOptions{}
	var value string
	var fromStdin bool
	set := &cobra.Command{Use: "set <name>", Short: "Create or update a workspace secret", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if strings.ContainsAny(name, "/?#") {
			return fmt.Errorf("invalid secret name")
		}
		hasVal := cmd.Flags().Changed("value")
		if hasVal == fromStdin {
			return fmt.Errorf("provide exactly one of --value or --value-stdin")
		}
		val := value
		if fromStdin {
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 8192+3))
			if err != nil {
				return fmt.Errorf("read secret: %w", err)
			}
			val = strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		}
		body, _ := json.Marshal(map[string]string{"value": val})
		data, err := setOpts.request(cmd, "PUT", "/secrets/"+url.PathEscape(name), body)
		if err != nil {
			return err
		}
		if setOpts.asJSON {
			return setOpts.output(cmd, data, false)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "saved %s\n", sanitizeField(name))
		return err
	}}
	setOpts.flags(set)
	set.Flags().StringVar(&value, "value", "", "secret value")
	set.Flags().BoolVar(&fromStdin, "value-stdin", false, "read secret value from stdin (strips one trailing newline)")

	delOpts := &clientOptions{}
	del := &cobra.Command{Use: "delete <name>", Short: "Delete a workspace secret", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if strings.ContainsAny(name, "/?#") {
			return fmt.Errorf("invalid secret name")
		}
		data, err := delOpts.request(cmd, "DELETE", "/secrets/"+url.PathEscape(name), nil)
		if err != nil {
			return err
		}
		if delOpts.asJSON {
			return delOpts.output(cmd, data, false)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "deleted %s\n", sanitizeField(name))
		return err
	}}
	delOpts.flags(del)
	parent.AddCommand(list, set, del)
}

func statsCommand() *cobra.Command {
	o := &clientOptions{}
	var window string
	cmd := &cobra.Command{Use: "stats [job_id]", Short: "Show workspace or job health statistics", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			if strings.ContainsAny(args[0], "/?#") {
				return fmt.Errorf("invalid job ID")
			}
			if cmd.Flags().Changed("window") {
				return fmt.Errorf("--window is only supported for workspace overview stats")
			}
			data, err := o.request(cmd, "GET", "/jobs/"+url.PathEscape(args[0]), nil)
			if err != nil {
				return err
			}
			var job map[string]any
			if err := json.Unmarshal(data, &job); err != nil {
				return fmt.Errorf("invalid API JSON: %w", err)
			}
			stats, _ := job["stats_24h"].(map[string]any)
			if stats == nil {
				stats = map[string]any{}
			}
			if o.asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(stats)
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "JOB\tRUNS\tSUCCEEDED\tFAILED\tSLA BREACHED\tP95 LAG")
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%sms\n", sanitizeField(job["id"]), sanitizeField(stats["runs"]), sanitizeField(stats["succeeded"]), sanitizeField(stats["failed"]), sanitizeField(stats["sla_breached"]), sanitizeField(stats["p95_start_lag_ms"]))
			return w.Flush()
		}
		q := url.Values{}
		if window != "" {
			q.Set("window", window)
		}
		data, err := o.request(cmd, "GET", "/stats/overview?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if o.asJSON {
			return o.output(cmd, data, false)
		}
		var overview map[string]any
		if err := json.Unmarshal(data, &overview); err != nil {
			return fmt.Errorf("invalid API JSON: %w", err)
		}
		jobsMap, _ := overview["jobs"].(map[string]any)
		runsMap, _ := overview["runs"].(map[string]any)
		lagsMap, _ := overview["start_lag_ms"].(map[string]any)
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(w, "WINDOW\t%s\n", sanitizeField(overview["window"]))
		if jobsMap != nil {
			_, _ = fmt.Fprintf(w, "JOBS\tactive=%s paused=%s disabled=%s completed=%s\n", sanitizeField(jobsMap["active"]), sanitizeField(jobsMap["paused"]), sanitizeField(jobsMap["disabled"]), sanitizeField(jobsMap["completed"]))
		}
		if runsMap != nil {
			_, _ = fmt.Fprintf(w, "RUNS\ttotal=%s succeeded=%s failed=%s skipped=%s\n", sanitizeField(runsMap["total"]), sanitizeField(runsMap["succeeded"]), sanitizeField(runsMap["failed"]), sanitizeField(runsMap["skipped"]))
		}
		if lagsMap != nil {
			_, _ = fmt.Fprintf(w, "START LAG\tp50=%sms p95=%sms p99=%sms\n", sanitizeField(lagsMap["p50"]), sanitizeField(lagsMap["p95"]), sanitizeField(lagsMap["p99"]))
		}
		return w.Flush()
	}}
	o.flags(cmd)
	cmd.Flags().StringVar(&window, "window", "24h", "overview window: 1h, 24h, 7d, or 30d")
	return cmd
}
func mcpCommand() *cobra.Command {
	o := &clientOptions{}
	var endpointPath string
	cmd := &cobra.Command{Use: "mcp", Short: "Bridge MCP HTTP to stdio", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if o.key == "" {
			return fmt.Errorf("set CRONPAD_API_KEY or --api-key")
		}
		endpoint, err := mcpserver.Endpoint(o.base, endpointPath)
		if err != nil {
			return err
		}
		return mcpserver.Proxy(cmd.Context(), endpoint, o.key, &mcp.StdioTransport{})
	}}
	o.flags(cmd)
	cmd.Flags().StringVar(&endpointPath, "path", "/mcp", "configured mcp.path")
	return cmd
}
