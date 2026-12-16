package cli

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

type prWatchRequest struct {
	PR  string `json:"pr"`
	Say string `json:"say"`
}

type prWatchView struct {
	ID               string     `json:"id"`
	SessionID        string     `json:"sessionId"`
	PRURL            string     `json:"prUrl"`
	PRNumber         int        `json:"prNumber,omitempty"`
	Say              string     `json:"say"`
	CreatedAt        time.Time  `json:"createdAt"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	FiredAt          *time.Time `json:"firedAt,omitempty"`
	Outcome          string     `json:"outcome,omitempty"`
	Delivery         string     `json:"delivery,omitempty"`
	DeliveredTo      string     `json:"deliveredTo,omitempty"`
	DeliveredAt      *time.Time `json:"deliveredAt,omitempty"`
	DeliveryFallback bool       `json:"deliveryFallback,omitempty"`
}

type prWatchResponse struct {
	PRURL    string       `json:"prUrl"`
	PRNumber int          `json:"prNumber,omitempty"`
	PRState  string       `json:"prState"`
	Watch    *prWatchView `json:"watch,omitempty"`
	Replaced bool         `json:"replaced,omitempty"`
}

type prWatchListResponse struct {
	Watches []prWatchView `json:"watches"`
}

func newPRWatchCommand(ctx *commandContext) *cobra.Command {
	var say, session string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "watch <pr-url | number>",
		Short: "Be told when a pull request merges or closes",
		Long: "Ask Orchestrator to send --say into this session when the pull request merges or closes without merging. " +
			"It fires once. If this session has ended by then, the message goes to the project's orchestrator. " +
			"Orchestrator must already track the pull request through a live session. If the session that owns it ends first, " +
			"the watch says it can no longer tell and you should check by hand. After 14 days it reports the pull request still open and ends. " +
			"Setting a watch again on the same pull request replaces its text and expiry. " +
			"A number is looked up among the pull requests tracked in this session's project.",
		Example: `  ao pr watch https://github.com/acme/widgets/pull/42 --say "Rebase the docs branch on develop and open its PR"
  ao pr watch 42 --say "Start the follow-up"
  ao pr watch ls
  ao pr watch rm prw_0b6f...`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := prWatchSession(session)
			if err != nil {
				return err
			}
			if strings.TrimSpace(say) == "" {
				return usageError{errors.New("usage: --say is required: the text to send when the pull request merges or closes")}
			}
			var res prWatchResponse
			if err := ctx.postJSON(cmd.Context(), prWatchesPath(id), prWatchRequest{PR: strings.TrimSpace(args[0]), Say: say}, &res); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			return printPRWatchResult(cmd.OutOrStdout(), res)
		},
	}
	cmd.Flags().StringVar(&say, "say", "", "Text to send into this session when the pull request merges or closes (required)")
	cmd.Flags().StringVar(&session, "session", "", "Session that receives the message (defaults to $AO_SESSION_ID)")
	ctx.bindJSON(cmd, &asJSON)
	cmd.AddCommand(newPRWatchListCommand(ctx), newPRWatchRemoveCommand(ctx))
	return cmd
}

func newPRWatchListCommand(ctx *commandContext) *cobra.Command {
	var session string
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List this session's pull request watches",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			id, err := prWatchSession(session)
			if err != nil {
				return err
			}
			path := prWatchesPath(id)
			if all {
				path += "?all=true"
			}
			var res prWatchListResponse
			if err := ctx.getJSON(cmd.Context(), path, &res); err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			return printPRWatches(cmd.OutOrStdout(), res.Watches)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Include watches that have already fired")
	cmd.Flags().StringVar(&session, "session", "", "Session whose watches to list (defaults to $AO_SESSION_ID)")
	ctx.bindJSON(cmd, &asJSON)
	return cmd
}

func newPRWatchRemoveCommand(ctx *commandContext) *cobra.Command {
	var session string
	cmd := &cobra.Command{
		Use:     "rm <watch-id>",
		Aliases: []string{"remove"},
		Short:   "Remove one of this session's watches before it fires",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := prWatchSession(session)
			if err != nil {
				return err
			}
			watchID := strings.TrimSpace(args[0])
			if watchID == "" {
				return usageError{errors.New("usage: watch id must not be blank")}
			}
			if err := ctx.deleteJSON(cmd.Context(), prWatchesPath(id)+"/"+url.PathEscape(watchID), nil); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "removed watch %s\n", watchID)
			return err
		},
	}
	cmd.Flags().StringVar(&session, "session", "", "Session that owns the watch (defaults to $AO_SESSION_ID)")
	return cmd
}

func prWatchSession(flag string) (string, error) {
	if id := strings.TrimSpace(flag); id != "" {
		return id, nil
	}
	if id := callerSession(); id != "" {
		return id, nil
	}
	return "", usageError{errors.New("usage: run this inside an Orchestrator session, or pass --session")}
}

func prWatchesPath(session string) string {
	return "sessions/" + url.PathEscape(session) + "/pr-watches"
}

func prWatchLabel(number int, prURL string) string {
	if number > 0 {
		return fmt.Sprintf("PR #%d", number)
	}
	return prURL
}

func printPRWatchResult(out io.Writer, res prWatchResponse) error {
	label := prWatchLabel(res.PRNumber, res.PRURL)
	switch {
	case res.PRState == "merged":
		_, err := fmt.Fprintf(out, "%s has already merged; no watch was set.\n%s\n", label, res.PRURL)
		return err
	case res.PRState == "closed":
		_, err := fmt.Fprintf(out, "%s was already closed without merging; no watch was set.\n%s\n", label, res.PRURL)
		return err
	case res.Watch == nil:
		_, err := fmt.Fprintf(out, "%s is %s; no watch was set.\n", label, res.PRState)
		return err
	}
	verb := "Watching"
	if res.Replaced {
		verb = "Updated the watch on"
	}
	_, err := fmt.Fprintf(out, "%s %s. Orchestrator sends your text into this session once it merges or closes, or on %s if it is still open.\n%s\nwatch %s\n",
		verb, label, res.Watch.ExpiresAt.Local().Format("Jan 2 15:04"), res.PRURL, res.Watch.ID)
	return err
}

func printPRWatches(out io.Writer, watches []prWatchView) error {
	if len(watches) == 0 {
		_, err := fmt.Fprintln(out, "no pull request watches")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tPR\tSTATE\tWHEN\tTEXT"); err != nil {
		return err
	}
	for _, w := range watches {
		state, when := "watching", "until "+w.ExpiresAt.Local().Format("Jan 2 15:04")
		if w.FiredAt != nil {
			state, when = w.Outcome, w.FiredAt.Local().Format("Jan 2 15:04")
			if w.DeliveryFallback && w.Delivery == "sent" {
				state += " (to orchestrator)"
			} else if w.Delivery != "" && w.Delivery != "sent" {
				state += " (" + strings.ReplaceAll(w.Delivery, "_", " ") + ")"
			}
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", w.ID, prWatchLabel(w.PRNumber, w.PRURL), state, when, prWatchExcerpt(w.Say)); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func prWatchExcerpt(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > 60 {
		return string(runes[:59]) + "…"
	}
	return text
}
