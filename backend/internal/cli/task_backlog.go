package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

type backlogTaskDTO struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"projectId"`
	Name         string     `json:"name"`
	Prompt       string     `json:"prompt"`
	IssueID      string     `json:"issueId,omitempty"`
	Harness      string     `json:"harness,omitempty"`
	Model        string     `json:"model,omitempty"`
	Effort       string     `json:"effort,omitempty"`
	Priority     string     `json:"priority"`
	Status       string     `json:"status"`
	Position     int        `json:"position,omitempty"`
	SessionID    string     `json:"sessionId,omitempty"`
	AttemptCount int64      `json:"attemptCount"`
	NotBefore    *time.Time `json:"notBefore,omitempty"`
	StartedAt    *time.Time `json:"startedAt,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	ErrorMessage string     `json:"errorMessage,omitempty"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	OriginTurnID string     `json:"originTurnId,omitempty"`
}

type backlogSlotsDTO struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type backlogProjectDTO struct {
	ProjectID string          `json:"projectId"`
	Slots     backlogSlotsDTO `json:"slots"`
	Hold      *backlogHoldDTO `json:"hold,omitempty"`
}

type backlogHoldDTO struct {
	Reason   string     `json:"reason"`
	Message  string     `json:"message"`
	Harness  string     `json:"harness,omitempty"`
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
}

type backlogTaskEnvelopeDTO struct {
	Task     backlogTaskDTO   `json:"task"`
	Position int              `json:"position"`
	Slots    *backlogSlotsDTO `json:"slots,omitempty"`
}

type backlogListDTO struct {
	Tasks      []backlogTaskDTO    `json:"tasks"`
	Projects   []backlogProjectDTO `json:"projects"`
	NextOffset *int64              `json:"nextOffset,omitempty"`
}

type enqueueBacklogTaskDTO struct {
	ClientRequestID  string `json:"clientRequestId,omitempty"`
	Name             string `json:"name,omitempty"`
	Prompt           string `json:"prompt"`
	IssueID          string `json:"issueId,omitempty"`
	Harness          string `json:"harness,omitempty"`
	Model            string `json:"model,omitempty"`
	Effort           string `json:"effort,omitempty"`
	Priority         string `json:"priority,omitempty"`
	ExpiresInSeconds int64  `json:"expiresInSeconds,omitempty"`
	StartIfAvailable bool   `json:"startIfAvailable,omitempty"`
}

type bumpBacklogTaskDTO struct {
	Priority *string `json:"priority,omitempty"`
}

func newTaskAddCommand(ctx *commandContext) *cobra.Command {
	var project, prompt, name, priority, issue, harness, model, effort, expires string
	var jsonOutput bool
	cmd := &cobra.Command{Use: "add", Short: "Queue a worker task", Args: usageArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		if strings.TrimSpace(project) == "" || strings.TrimSpace(prompt) == "" {
			return usageError{errors.New("--project and --prompt are required")}
		}
		priority, err := parseBacklogPriorityFlag(priority)
		if err != nil {
			return err
		}
		expiresIn, err := parseBacklogExpiry(expires)
		if err != nil {
			return err
		}
		body := enqueueBacklogTaskDTO{Name: name, Prompt: prompt, IssueID: issue, Harness: harness, Model: model, Effort: effort, Priority: priority, ExpiresInSeconds: int64(expiresIn / time.Second)}
		response, err := ctx.enqueueBacklogTask(cmd.Context(), project, body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), response)
		}
		return writeBacklogEnqueue(cmd.OutOrStdout(), response)
	}}
	f := cmd.Flags()
	f.StringVar(&project, "project", "", "Project id (required)")
	f.StringVar(&prompt, "prompt", "", "Worker task prompt (required)")
	f.StringVar(&name, "name", "", "Display name")
	f.StringVar(&priority, "priority", "normal", "Priority: urgent, high, normal or low")
	f.StringVar(&issue, "issue", "", "Tracker issue id")
	f.StringVar(&harness, "agent", "", "Agent harness (empty uses the project worker default)")
	f.StringVar(&model, "model", "", "Agent model override")
	f.StringVar(&effort, "effort", "", "Agent reasoning effort override")
	f.StringVar(&expires, "expires", "7d", "How long the task may wait (for example 12h or 7d)")
	ctx.bindJSON(cmd, &jsonOutput)
	return cmd
}

func (c *commandContext) enqueueBacklogTask(ctx context.Context, project string, body enqueueBacklogTaskDTO) (backlogTaskEnvelopeDTO, error) {
	var response backlogTaskEnvelopeDTO
	path := "projects/" + url.PathEscape(project) + "/backlog"
	post := c.postJSON
	if body.StartIfAvailable {
		post = c.postSetupJSON
	}
	err := post(ctx, path, body, &response)
	return response, err
}

func writeBacklogEnqueue(out io.Writer, response backlogTaskEnvelopeDTO) error {
	task := response.Task
	var message string
	switch {
	// Only a repeated --request-id gets a finished task back.
	case task.SessionID != "" && task.Status == "finished":
		message = fmt.Sprintf("Backlog task %s in %s already finished in session %s, so nothing was started; use a new --request-id to run it again", task.ID, task.ProjectID, task.SessionID)
	// A failed task can still name the session its launch made.
	case task.SessionID != "" && task.Status != "failed":
		message = fmt.Sprintf("spawned session %s %q (backlog task %s)", task.SessionID, task.Name, task.ID)
	case task.Status != "" && task.Status != "queued":
		message = fmt.Sprintf("Backlog task %s in %s is %s", task.ID, task.ProjectID, task.Status)
		if task.ErrorMessage != "" {
			message += ": " + task.ErrorMessage
		}
	case response.Position > 0:
		message = fmt.Sprintf("Queued %s at position %d in %s", task.ID, response.Position, task.ProjectID)
	default:
		message = fmt.Sprintf("Queued %s in %s", task.ID, task.ProjectID)
	}
	if response.Slots != nil {
		message += fmt.Sprintf(" (%d of %d backlog slots in use)", response.Slots.Used, response.Slots.Limit)
	}
	_, err := fmt.Fprintln(out, message)
	return err
}

func newTaskListCommand(ctx *commandContext) *cobra.Command {
	var project string
	var all, jsonOutput bool
	var offset int64
	cmd := &cobra.Command{Use: "ls", Aliases: []string{"list"}, Short: "List queued project tasks", Args: usageArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		query := url.Values{}
		if strings.TrimSpace(project) != "" {
			query.Set("project", strings.TrimSpace(project))
		}
		if all {
			query.Set("all", "true")
		}
		if offset < 0 {
			return usageError{errors.New("--offset must be non-negative")}
		}
		if offset > 0 {
			query.Set("offset", strconv.FormatInt(offset, 10))
		}
		var response backlogListDTO
		if err := ctx.getJSON(cmd.Context(), apiPath("backlog", query), &response); err != nil {
			return err
		}
		if response.Tasks == nil {
			response.Tasks = []backlogTaskDTO{}
		}
		if response.Projects == nil {
			response.Projects = []backlogProjectDTO{}
		}
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), response)
		}
		writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(writer, "ID\tPRI\tPOS\tSTATUS\tPROJECT\tNAME\tAGE\tSESSION")
		for _, task := range response.Tasks {
			position := "-"
			if task.Position > 0 {
				position = strconv.Itoa(task.Position)
			}
			_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", task.ID, task.Priority, position, task.Status, task.ProjectID, emptyDash(task.Name), formatSessionAge(ctx.deps.Now().Sub(task.CreatedAt)), emptyDash(task.SessionID))
		}
		if err := writer.Flush(); err != nil {
			return err
		}
		for _, summary := range response.Projects {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %d of %d backlog slots in use · this queue is per machine\n", summary.ProjectID, summary.Slots.Used, summary.Slots.Limit); err != nil {
				return err
			}
			if hold := summary.Hold; hold != nil {
				reset := ""
				if hold.ResetsAt != nil {
					reset = " Resets " + hold.ResetsAt.Local().Format("Mon Jan 2 15:04 MST") + "."
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: starts held. %s%s\n", summary.ProjectID, hold.Message, reset); err != nil {
					return err
				}
			}
		}
		if response.NextOffset != nil {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "More tasks are available. Repeat with the same filters and --offset %d.\n", *response.NextOffset)
			return err
		}
		return nil
	}}
	cmd.Flags().StringVar(&project, "project", "", "Filter by project id; --orchestrator is an alias")
	aliasOrchestratorFlag(cmd.Flags())
	cmd.Flags().BoolVar(&all, "all", false, "Include finished, failed, removed and expired tasks")
	cmd.Flags().Int64Var(&offset, "offset", 0, "Start at this offset in the current ordering (500 tasks per page)")
	ctx.bindJSON(cmd, &jsonOutput)
	return cmd
}

func newTaskRemoveCommand(ctx *commandContext) *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{Use: "rm <task-id>", Aliases: []string{"remove"}, Short: "Remove a queued task", Args: usageArgs(cobra.ExactArgs(1)), RunE: func(cmd *cobra.Command, args []string) error {
		id := strings.TrimSpace(args[0])
		if id == "" {
			return usageError{errors.New("task id is required")}
		}
		if err := ctx.deleteJSON(cmd.Context(), "backlog/"+url.PathEscape(id), nil); err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"removed": true, "taskId": id})
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "Removed %s\n", id)
		return err
	}}
	ctx.bindJSON(cmd, &jsonOutput)
	return cmd
}

func newTaskBumpCommand(ctx *commandContext) *cobra.Command {
	var priority string
	var jsonOutput bool
	cmd := &cobra.Command{Use: "bump <task-id>", Short: "Move a queued task to the front of its priority band", Args: usageArgs(cobra.ExactArgs(1)), RunE: func(cmd *cobra.Command, args []string) error {
		id := strings.TrimSpace(args[0])
		if id == "" {
			return usageError{errors.New("task id is required")}
		}
		body := bumpBacklogTaskDTO{}
		if cmd.Flags().Changed("priority") {
			parsed, err := parseBacklogPriorityFlag(priority)
			if err != nil {
				return err
			}
			body.Priority = &parsed
		}
		var response backlogTaskEnvelopeDTO
		if err := ctx.postJSON(cmd.Context(), "backlog/"+url.PathEscape(id)+"/bump", body, &response); err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), response)
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "Moved %s to position %d (%s)\n", response.Task.ID, response.Position, response.Task.Priority)
		return err
	}}
	cmd.Flags().StringVar(&priority, "priority", "", "Move into priority: urgent, high, normal or low")
	ctx.bindJSON(cmd, &jsonOutput)
	return cmd
}

func parseBacklogPriorityFlag(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "urgent", "high", "normal", "low":
		return value, nil
	default:
		return "", usageError{fmt.Errorf("--priority must be urgent, high, normal or low")}
	}
}

func parseBacklogExpiry(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	var (
		duration time.Duration
		err      error
	)
	if strings.HasSuffix(value, "d") {
		days, parseErr := strconv.ParseInt(strings.TrimSuffix(value, "d"), 10, 64)
		if parseErr == nil && days > 0 && days <= int64((time.Duration(1<<63-1))/(24*time.Hour)) {
			duration = time.Duration(days) * 24 * time.Hour
		} else {
			err = parseErr
		}
	} else {
		duration, err = time.ParseDuration(value)
	}
	if err != nil || duration <= 0 || duration%time.Second != 0 {
		return 0, usageError{fmt.Errorf("--expires must be a positive whole-second duration such as 12h or 7d")}
	}
	return duration, nil
}
