package cli

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/registry"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type sendOptions struct {
	files           []string
	session         string
	message         string
	steer           bool
	clientMessageID string
	recoverOnly     bool
	wait            bool
	timeout         time.Duration
	// result is set for --json: it is filled in and nothing else is printed.
	result *sendResult
}

// sendResult is what `ao send --json` prints.
type sendResult struct {
	SessionID       string                  `json:"sessionId"`
	URL             string                  `json:"url,omitempty"`
	ClientMessageID string                  `json:"clientMessageId,omitempty"`
	Delivery        *steerOrSendAPIResponse `json:"delivery,omitempty"`
	// DeliveryState is the daemon's delivery state for a plain send:
	// seen_active, dispatched, queued or accepted. Empty from an older daemon.
	DeliveryState string             `json:"deliveryState,omitempty"`
	Wait          *sessionWaitResult `json:"wait,omitempty"`
	Reply         string             `json:"reply,omitempty"`
}

// sendAPIResponse mirrors the daemon's SendSessionMessageResponse; only the
// session link and the delivery state are read.
type sendAPIResponse struct {
	URL      string `json:"url"`
	Delivery string `json:"delivery"`
}

// sendAPIRequest mirrors the daemon's SendSessionMessageRequest body for
// POST /api/v1/sessions/{id}/send. The CLI keeps its own copy so it need not
// import httpd.
type sendAPIRequest struct {
	ClientMessageID    string         `json:"clientMessageId,omitempty"`
	UserAuthored       bool           `json:"userAuthored,omitempty"`
	AutomationAuthored bool           `json:"automationAuthored,omitempty"`
	SenderSessionID    string         `json:"senderSessionId,omitempty"`
	SenderName         string         `json:"senderName,omitempty"`
	SenderHost         *senderHostAPI `json:"senderHost,omitempty"`
	Message            string         `json:"message"`
}

type senderHostAPI struct {
	HostID    string `json:"hostId"`
	SessionID string `json:"sessionId"`
	ProjectID string `json:"projectId,omitempty"`
}

// The steering DTOs mirror the daemon conversation API without coupling the
// thin CLI to the HTTP controller package.
type conversationMessageAPIRequest struct {
	Text               string         `json:"text"`
	ClientMessageID    string         `json:"clientMessageId"`
	SenderSessionID    string         `json:"senderSessionId,omitempty"`
	SenderName         string         `json:"senderName,omitempty"`
	SenderHost         *senderHostAPI `json:"senderHost,omitempty"`
	AutomationAuthored bool           `json:"automationAuthored,omitempty"`
	RecoverOnly        bool           `json:"recoverOnly,omitempty"`
	StartedFrom        string         `json:"startedFrom,omitempty"`
}

type steerOrSendAPIResponse struct {
	Outcome        string `json:"outcome"`
	TurnID         string `json:"turnId"`
	ProviderTurnID string `json:"providerTurnId"`
	ActivityID     string `json:"activityId"`
	State          string `json:"state"`
	Duplicate      bool   `json:"duplicate"`
}

func newSendCommand(ctx *commandContext) *cobra.Command {
	var opts sendOptions
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "send [session] [message]",
		Short: "Send a message to a running agent session",
		Long: "Send a message to a running agent session.\n\n" +
			"Name the session and message as arguments (`ao send <session> \"<message>\"`)\n" +
			"or with --session and --message. Quote the message as one argument: in an\n" +
			"unquoted message, words that look like flags, such as --wait, are read as\n" +
			"flags, and more than two arguments is refused. Put -- before a message that\n" +
			"starts with a dash: ao send <session> -- \"--steer is broken\".\n\n" +
			"A plain send prints what the daemon knew when it answered: the agent was\n" +
			"seen taking the message up, a Chat turn was started with it, it was queued,\n" +
			"or it was only accepted. None of these means the agent acted on it.\n\n" +
			"This messages agents, not shell terminals. To type a command into one of\n" +
			"this session's terminal tabs, use `ao pane run <tab> <command>` or\n" +
			"`ao pane send <tab> <text>`; `ao pane` lists the terminal tab keys.\n\n" +
			"With --wait, block until the session next finishes a turn or asks for an\n" +
			"answer, with the exit codes of `ao session wait`. A state the session was\n" +
			"already in before the message does not count. With --json as well, the\n" +
			"result includes the agent's reply.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.applyArgs(cmd, args); err != nil {
				return err
			}
			if asJSON {
				opts.result = &sendResult{}
			}
			if opts.wait {
				return ctx.sendAndWait(cmd, opts)
			}
			if cmd.Flags().Changed("timeout") {
				return usageError{errors.New("usage: --timeout needs --wait")}
			}
			delivery, err := ctx.sendMessage(cmd.Context(), opts)
			if err != nil {
				return err
			}
			if opts.result != nil {
				if opts.result.URL == "" {
					opts.result.URL = ctx.sessionURL(cmd.Context(), opts.result.SessionID)
				}
				return writeJSON(cmd.OutOrStdout(), opts.result)
			}
			ctx.printSendDelivery(opts, delivery)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&opts.files, "attach", nil, "File to send from this machine (repeat for more files)")
	cmd.Flags().StringVar(&opts.session, "session", "", "Session id (required unless given as the first argument)")
	cmd.Flags().StringVar(&opts.message, "message", "", "Message body (optional with --attach or --recover-only)")
	cmd.Flags().BoolVar(&opts.steer, "steer", false, "Steer an active Chat turn, or start the next turn when idle")
	cmd.Flags().StringVar(&opts.clientMessageID, "client-message-id", "", "Stable delivery handle for --steer or --attach")
	cmd.Flags().BoolVar(&opts.recoverOnly, "recover-only", false, "Recover a steering result without contacting the provider")
	cmd.Flags().BoolVar(&opts.wait, "wait", false, "After sending, wait until the session finishes a turn or asks for an answer")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", 10*time.Minute, "With --wait, give up after this long and exit 4")
	ctx.bindJSON(cmd, &asJSON)
	return cmd
}

func (c *commandContext) sendAndWait(cmd *cobra.Command, opts sendOptions) error {
	if opts.recoverOnly {
		return usageError{errors.New("usage: --wait cannot be combined with --recover-only")}
	}
	if c.host != "" && c.daemonHosted() {
		return usageError{errors.New("--host doesn't take --wait")}
	}
	if err := opts.usage(); err != nil {
		return err
	}
	if opts.timeout <= 0 {
		return usageError{errors.New("usage: --timeout must be above zero")}
	}
	session := strings.TrimSpace(opts.session)
	if session == "" {
		return usageError{errors.New("usage: --session is required")}
	}
	var before sessionResponse
	if err := c.getJSON(cmd.Context(), "sessions/"+url.PathEscape(session), &before); err != nil {
		return err
	}
	if before.Session.Activity.State == "active" && !opts.steer {
		return errors.New(c.onHost(fmt.Sprintf("%[1]s is in the middle of a turn, so --wait would return when that turn ends, before this message is answered; "+
			"run `ao session wait %[1]s` first, or add --steer. The message was not sent", session)))
	}
	delivery, err := c.sendMessage(cmd.Context(), opts)
	if err != nil {
		return err
	}
	c.printSendDelivery(opts, delivery)
	if opts.steer && delivery == "queued" {
		if opts.result != nil {
			if err := writeJSON(cmd.OutOrStdout(), opts.result); err != nil {
				return err
			}
		}
		return errors.New(c.onHost(fmt.Sprintf("the message was sent, but the running turn of %[1]s did not take it, so it is queued behind that turn; do not send it again. "+
			"Read the answer later with `ao session history %[1]s --limit 1`", session)))
	}
	var wait sessionWaitResult
	waitOpts := sessionWaitOptions{
		timeout: opts.timeout, interval: 2 * time.Second,
		after: map[string]time.Time{session: before.Session.Activity.LastActivityAt},
	}
	if opts.result != nil {
		waitOpts.result = &wait
	}
	err = c.waitForSessions(cmd, []string{session}, waitOpts)
	var outcome exitError
	if err != nil && !errors.As(err, &outcome) {
		err = fmt.Errorf("the message was sent, but waiting for the session failed; do not send it again: %w", err)
	}
	if opts.result == nil {
		return err
	}
	if opts.result.URL == "" {
		opts.result.URL = before.Session.URL
	}
	if wait.SessionID != "" {
		opts.result.Wait = &wait
	}
	if err == nil {
		var history sessionHistoryResponse
		if readErr := c.getJSON(cmd.Context(), "sessions/"+url.PathEscape(session)+"/history?limit=1", &history); readErr != nil {
			err = fmt.Errorf("the message was sent and answered, but reading the reply failed; read it with %s: %w",
				c.onHost(fmt.Sprintf("`ao session history %s --limit 1`", session)), readErr)
		} else if len(history.Turns) > 0 {
			opts.result.Reply = history.Turns[0].AgentResponse
		}
	}
	if writeErr := writeJSON(cmd.OutOrStdout(), opts.result); writeErr != nil {
		return writeErr
	}
	return err
}

// applyArgs fills the session and message from `ao send <session> [message]`.
// The message must be one argument: flags stay interspersed so a trailing
// --wait or --steer works, which means an unquoted `--steer` inside the
// message would be taken as a flag and dropped from the text. More than two
// arguments is that mistake, so it is refused instead of joined. With
// --session, the one argument is the message. A positional value and its flag
// together are refused rather than one silently winning.
func (opts *sendOptions) applyArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	message := args[len(args)-1]
	if cmd.Flags().Changed("session") {
		// `ao send --session <id> "<message>"`: the one argument is the message.
		if len(args) > 1 {
			return usageError{fmt.Errorf("usage: with --session, ao send takes one message, got %d arguments; "+
				"give the session either as an argument or with --session, and quote the message: "+
				"ao send --session %s \"<message>\"", len(args), opts.session)}
		}
	} else {
		if len(args) > 2 {
			return usageError{fmt.Errorf("usage: ao send takes the session and one message, got %d arguments; "+
				"quote the message: ao send %s \"<message>\"", len(args), args[0])}
		}
		opts.session = args[0]
		if len(args) == 1 {
			return nil
		}
	}
	if cmd.Flags().Changed("message") {
		return usageError{errors.New("usage: give the message either as an argument or with --message, not both")}
	}
	opts.message = message
	return nil
}

// printSendDelivery reports a plain send's success with only the fact the
// daemon reported. No state claims the agent acted on the message, and an
// older daemon that reports none is treated as accepted. Steering prints its
// own receipt, and --json prints only the JSON result.
func (c *commandContext) printSendDelivery(opts sendOptions, delivery string) {
	if opts.steer || opts.result != nil {
		return
	}
	_ = writeSendDelivery(c.deps.Out, strings.TrimSpace(opts.session)+c.resolvedBySuffix(), delivery)
}

func writeSendDelivery(out io.Writer, session, delivery string) error {
	var line string
	switch delivery {
	case "seen_active":
		line = "Orchestrator delivered the message to %s, and the agent was seen taking it up."
	case "dispatched":
		line = "Orchestrator started a new turn in %s with the message; the agent has not been seen taking it up yet."
	case "queued":
		line = "Orchestrator queued the message for %s; delivery to the agent is not confirmed."
	default:
		line = "Orchestrator accepted the message for %s; delivery to the agent is not confirmed."
	}
	_, err := fmt.Fprintf(out, line+"\n", session)
	return err
}

func (opts sendOptions) usage() error {
	if opts.recoverOnly && !opts.steer {
		return usageError{errors.New("usage: --recover-only requires --steer")}
	}
	if len(opts.files) > 0 && opts.recoverOnly {
		return usageError{errors.New("usage: --attach cannot be combined with --recover-only")}
	}
	if strings.TrimSpace(opts.clientMessageID) != "" && !opts.steer && len(opts.files) == 0 {
		return usageError{errors.New("usage: --client-message-id requires --steer or --attach")}
	}
	if opts.recoverOnly && strings.TrimSpace(opts.clientMessageID) == "" {
		return usageError{errors.New("usage: --recover-only requires --client-message-id")}
	}
	if !opts.recoverOnly && len(opts.files) == 0 && strings.TrimSpace(opts.message) == "" {
		return usageError{errors.New("usage: --message is required")}
	}
	return nil
}

// sendMessage sends the message and, for a plain send, returns the daemon's
// delivery state (empty from a daemon that does not report one). Steering
// prints its own receipt and returns its outcome.
func (c *commandContext) sendMessage(ctx context.Context, opts sendOptions) (string, error) {
	if err := opts.usage(); err != nil {
		return "", err
	}
	session := strings.TrimSpace(opts.session)
	if session == "" {
		return "", usageError{errors.New("usage: --session is required")}
	}
	if opts.result != nil {
		opts.result.SessionID = session
	}
	opts.clientMessageID = strings.TrimSpace(opts.clientMessageID)
	handle := deliveryHandle(strings.TrimSpace(opts.clientMessageID), opts.files)
	toCloud := c.onCloud() && !c.daemonHosted()
	if toCloud && handle == "" {
		handle = uuid.NewString()
	}
	message := opts.message
	var source messageSource
	if c.remote != nil && opts.recoverOnly {
		// Receipt recovery sends no message, so it needs neither source provenance nor a live source daemon.
		c.remote.identityPinRequired = true
	} else {
		// A marked message is wrapped for a terminal, where a command would not run.
		command := strings.HasPrefix(strings.TrimSpace(opts.message), "/")
		if command && c.fromSession != "" && !c.onCloud() {
			// A session's file path is not a command.
			command = strings.Count(strings.Fields(opts.message)[0], "/") == 1
		}
		var err error
		if source, err = c.messageSource(ctx, !command && !opts.recoverOnly); err != nil {
			return "", err
		}
		if c.remote == nil && source.senderSessionID == "" && command {
			source.prefix = ""
		}
		if !opts.recoverOnly {
			if c.remote == nil || source.senderHost == nil {
				message = domain.WithoutSenderHeader(message, source.senderName, source.senderSessionID)
			}
			message = source.prefix + message
		}
	}

	// PathEscape: session ids are already "-"/digit safe, but may later come
	// from sanitized issue refs; keep the URL well-formed regardless.
	path := "sessions/" + url.PathEscape(session)
	if !opts.steer {
		// Read the receipt leniently: an older daemon or a 204 may carry less.
		raw := &rawResponse{}
		err := c.retryWhileCode(ctx, []string{"CHAT_INTERFACE_TRANSITION"}, func() error {
			return c.postMessage(ctx, path+"/send", sendAPIRequest{
				ClientMessageID: handle, Message: message, SenderSessionID: source.senderSessionID, SenderName: source.senderName, SenderHost: source.senderHost,
				UserAuthored: source.userAuthored, AutomationAuthored: source.automationAuthored,
			}, raw, opts.files, handle)
		})
		if err != nil && !raw.succeeded {
			var refused apiResponseError
			var cut *json.SyntaxError
			if toCloud && len(opts.files) == 0 && (errors.Is(err, errDaemonUnavailable) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &cut) || errors.As(err, &refused) && refused.StatusCode >= 500) {
				return "", fmt.Errorf("%w; the message may have arrived; repeat the same command with --steer --client-message-id %s, which cannot deliver it twice", err, handle)
			}
			return "", err
		}
		var receipt sendAPIResponse
		_ = json.Unmarshal(raw.body, &receipt)
		delivery := receipt.Delivery
		if err != nil {
			// The daemon took the message; failing here would invite a second send.
			delivery = "accepted"
		}
		switch delivery {
		case "", "seen_active", "dispatched", "queued", "accepted":
			// Empty is an older daemon that reports no state.
		default:
			// A state this CLI does not know only says the daemon accepted it.
			delivery = "accepted"
		}
		if opts.result != nil {
			opts.result.ClientMessageID = handle
			opts.result.URL = receipt.URL
			opts.result.DeliveryState = delivery
		}
		return delivery, nil
	}
	return c.steerMessage(ctx, path, message, source.senderSessionID, source.senderName, source.senderHost, handle, source.automationAuthored, opts.recoverOnly, opts.result, opts.files)
}

// messageSource is who a message comes from: the text put in front of it and what the receiving daemon is told.
type messageSource struct {
	prefix             string
	senderSessionID    string
	senderName         string
	senderHost         *senderHostAPI
	userAuthored       bool
	automationAuthored bool
}

func (c *commandContext) messageSource(ctx context.Context, markSession bool) (messageSource, error) {
	if c.remote == nil {
		name, session, host := c.sender(ctx)
		prefix := "[from " + session + "] "
		if session == "" {
			prefix = "[via " + name + "] "
		}
		source := messageSource{prefix: prefix, senderSessionID: session, senderName: name, senderHost: host, userAuthored: session == ""}
		if markSession && c.host != "" && !c.onCloud() && c.fromSession != "" {
			if err := c.requireRemoteCoordinationCapability(ctx, coordinationCapabilityAutomationAuthored); err != nil {
				// A machine that did not answer is not an old one.
				if errors.Is(err, errDaemonUnavailable) {
					return messageSource{}, errors.Unwrap(err)
				}
				return messageSource{}, fmt.Errorf("remote automation provenance is unavailable: %w", err)
			}
			source.userAuthored, source.automationAuthored = false, true
		}
		return source, nil
	}
	c.remote.identityPinRequired = true
	session := callerSession()
	if session == "" {
		return messageSource{userAuthored: true}, nil
	}
	// Session ids are host-local, so a session that is not on the target's own host is named, never resolved.
	sourceHostID, sameHost, err := c.remoteRelationToSource(ctx, session)
	if err != nil {
		return messageSource{}, err
	}
	if sameHost {
		return messageSource{prefix: "[from " + session + "] ", senderSessionID: session}, nil
	}
	if err := c.requireRemoteCoordinationCapability(ctx, coordinationCapabilityAutomationAuthored); err != nil {
		return messageSource{}, fmt.Errorf("remote automation provenance is unavailable: %w", err)
	}
	source := messageSource{prefix: "[from " + session + " on " + sourceHostID + "] ", automationAuthored: true}
	if c.remote.hostID != "" {
		source.senderName, source.senderHost = c.briefSender(ctx, sourceHostID)
	}
	return source, nil
}

func (c *commandContext) sender(ctx context.Context) (name, session string, host *senderHostAPI) {
	name = c.fromSession
	if name != "" && c.host == "" {
		return "", name, nil
	}
	if name == "" {
		name = "ao send"
		if match, ok := registry.DetectCaller(os.Getenv); ok {
			name = string(match.Harness)
		}
	}
	if c.host != "" {
		label, hostID := c.localHost(ctx)
		name += " on " + label
		host = senderOnHost(hostID, c.fromSession)
	}
	return cleanSenderName(name), "", host
}

func (c *commandContext) localHost(ctx context.Context) (label, hostID string) {
	var status remoteHostStatus
	local := &commandContext{deps: c.deps}
	if local.doJSON(ctx, http.MethodGet, "mobile/status", nil, &status) == nil {
		hostID = status.HostID
		if login, err := readCLILogin(); err == nil && login != nil {
			for _, host := range login.Hosts {
				if host.HostID == hostID && host.Label != "" {
					return host.Label, hostID
				}
			}
		}
	}
	name, _ := os.Hostname()
	return fitHostLabel(name), hostID
}

func (c *commandContext) steerMessage(
	ctx context.Context,
	sessionPath, message, sender, senderName string,
	senderHost *senderHostAPI,
	clientMessageID string,
	automationAuthored, recoverOnly bool,
	into *sendResult, files []string,
) (string, error) {
	if clientMessageID == "" {
		clientMessageID = uuid.NewString()
	}
	var result steerOrSendAPIResponse
	err := c.postMessage(ctx, sessionPath+"/conversation/steer-or-send", conversationMessageAPIRequest{
		Text: message, ClientMessageID: clientMessageID, SenderSessionID: sender, SenderName: senderName, SenderHost: senderHost,
		AutomationAuthored: automationAuthored, RecoverOnly: recoverOnly,
	}, &result, files, clientMessageID)
	if err != nil {
		var preflightErr remotePreflightError
		if errors.As(err, &preflightErr) {
			if recoverOnly {
				return "", fmt.Errorf("%w; recovery request was not sent; retry the same recovery command with delivery handle %s", err, clientMessageID)
			}
			return "", fmt.Errorf("%w; steering request was not sent; retry the original command with the same --client-message-id %s", err, clientMessageID)
		}
		var responseErr apiResponseError
		hasResponseErr := errors.As(err, &responseErr)
		if recoverOnly && hasResponseErr && responseErr.ErrorBody.Code == "CHAT_MESSAGE_NOT_RECEIVED" {
			return "", fmt.Errorf("%w; nothing was delivered under handle %s, so it is safe to send again with --client-message-id %s",
				err, clientMessageID, clientMessageID)
		}
		if hasResponseErr && responseErr.ErrorBody.Code == "CHAT_STEER_UNCERTAIN" {
			if recoverOnly {
				return "", fmt.Errorf("%w; delivery handle %s remains unresolved and was not resent", err, clientMessageID)
			}
			return "", fmt.Errorf("%w; recover this delivery without resending it: %s", err,
				c.steeringRecoveryCommand(strings.TrimPrefix(sessionPath, "sessions/"), clientMessageID))
		}
		if len(files) > 0 {
			return "", err
		}
		if errors.Is(err, errDaemonUnavailable) || !hasResponseErr || responseErr.StatusCode >= 500 {
			if c.onCloud() {
				return "", fmt.Errorf("%w; outcome is unknown for delivery handle %s; retry safely with --client-message-id %s", err, clientMessageID, clientMessageID)
			}
			return "", fmt.Errorf(
				"%w; outcome is unknown for delivery handle %s; recover without resending it: %s",
				err, clientMessageID,
				c.steeringRecoveryCommand(strings.TrimPrefix(sessionPath, "sessions/"), clientMessageID))
		}
		return "", err
	}
	if into != nil {
		into.ClientMessageID = clientMessageID
		into.Delivery = &result
		return result.Outcome, nil
	}

	if result.Outcome == "steered" {
		if recoverOnly {
			_, _ = fmt.Fprintf(c.deps.Out,
				"Recovered steering receipt%s for turn %s with delivery handle %s; agent action is not confirmed.\n",
				c.resolvedBySuffix(), result.ProviderTurnID, clientMessageID)
			return result.Outcome, nil
		}
		_, _ = fmt.Fprintf(c.deps.Out,
			"Steering accepted%s by provider for active turn %s with delivery handle %s; agent action is not confirmed.\n",
			c.resolvedBySuffix(), result.ProviderTurnID, clientMessageID)
		return result.Outcome, nil
	}
	if result.Outcome == "queued" {
		return result.Outcome, writeSendDelivery(c.deps.Out, strings.TrimPrefix(sessionPath, "sessions/"), result.Outcome)
	}
	if result.Outcome == "accepted" {
		_, _ = fmt.Fprintf(c.deps.Out, "Orchestrator accepted the message for %s; delivery to the agent is not confirmed.\n", strings.TrimPrefix(sessionPath, "sessions/"))
		return result.Outcome, nil
	}
	if result.Duplicate {
		_, _ = fmt.Fprintf(c.deps.Out, "Message was already accepted%s; delivery state is unchanged.\n", c.resolvedBySuffix())
		return result.Outcome, nil
	}
	_, _ = fmt.Fprintf(c.deps.Out,
		"No active turn to steer. Message accepted%s as a normal Chat turn in %s state with delivery handle %s; provider delivery is not confirmed.\n",
		c.resolvedBySuffix(), result.State, clientMessageID)
	return result.Outcome, nil
}

func (c *commandContext) steeringRecoveryCommand(sessionID, clientMessageID string) string {
	if c.remote == nil && c.host != "" {
		return c.onHost(fmt.Sprintf("`ao send --session %s --steer --recover-only --client-message-id %s`", sessionID, clientMessageID))
	}
	return c.steeringRecoveryCommandForOS(runtime.GOOS, sessionID, clientMessageID)
}

func (c *commandContext) steeringRecoveryCommandForOS(goos, sessionID, clientMessageID string) string {
	remoteArgs := c.remoteRetryArguments()
	args := make([]string, 0, 1+len(remoteArgs)+6)
	args = append(args, "send")
	args = append(args, remoteArgs...)
	args = append(args, "--session", sessionID, "--steer", "--recover-only", "--client-message-id", clientMessageID)
	if goos == "windows" {
		return powershellEncodedAOCommand(args)
	}
	rendered := []string{"ao"}
	for _, arg := range args {
		rendered = append(rendered, quoteCommandArgument(arg))
	}
	return strings.Join(rendered, " ")
}

// powershellEncodedAOCommand is safe to paste into PowerShell or Command
// Prompt: the outer command contains only Base64, and PowerShell receives each
// original value as a single-quoted literal after decoding it.
func powershellEncodedAOCommand(args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, "& ao")
	for _, arg := range args {
		parts = append(parts, "'"+strings.ReplaceAll(arg, "'", "''")+"'")
	}
	units := utf16.Encode([]rune(strings.Join(parts, " ")))
	raw := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(raw[2*i:], unit)
	}
	return "powershell.exe -NoProfile -EncodedCommand " + base64.StdEncoding.EncodeToString(raw)
}
