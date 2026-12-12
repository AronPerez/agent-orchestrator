package connectors

import (
	"context"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	hiddenValue    = "***"
	maxNameBytes   = 64
	maxURLBytes    = 2048
	maxValueBytes  = 8192
	maxArgs        = 64
	maxSecretPairs = 32
	maxErrorBytes  = 500
)

var (
	keyPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	envPattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	headerPattern = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_` + "`" + `|~-]+$`)
	slugRun       = regexp.MustCompile(`[^a-z0-9]+`)
	reservedKeys  = map[string]bool{"ao": true, "import": true, "proposals": true}
)

// Service owns the connector list and its secret values.
type Service struct {
	mu       sync.Mutex
	path     string
	baseURL  atomic.Value
	http     *http.Client
	now      func() time.Time
	loaded   bool
	records  []record
	signIns  map[string]*signIn
	finished map[string]finishedSignIn
	swept    time.Time
	sources  map[string]*savingSource

	sessions       map[string]*sessionUse
	sessionLookup  func(ctx context.Context, sessionID string) (projectID string, open bool)
	importProjects func(ctx context.Context) []ImportProject
	proposals      map[string]*Proposal
	tokenKey       []byte
}

// New returns a Service that keeps its file in dataDir. baseURL is the loopback address of the daemon.
func New(dataDir, baseURL string) *Service {
	s := &Service{
		path: filepath.Join(dataDir, fileName),
		http: &http.Client{Timeout: 30 * time.Second}, now: time.Now,
		signIns: map[string]*signIn{}, finished: map[string]finishedSignIn{}, sources: map[string]*savingSource{}, sessions: map[string]*sessionUse{},
	}
	s.SetBaseURL(baseURL)
	return s
}

// SetBaseURL sets the loopback address the daemon bound.
func (s *Service) SetBaseURL(baseURL string) {
	s.baseURL.Store(strings.TrimRight(baseURL, "/"))
}

func (s *Service) base() string {
	base, _ := s.baseURL.Load().(string)
	return base
}

// List returns every connector in name order.
func (s *Service) List(_ context.Context) ([]Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	out := make([]Connector, 0, len(s.records))
	for i := range s.records {
		out = append(out, s.records[i].public())
	}
	slices.SortFunc(out, func(a, b Connector) int { return strings.Compare(a.Name+a.Key, b.Name+b.Key) })
	return out, nil
}

// Get returns one connector by ID or key.
func (s *Service) Get(_ context.Context, ref string) (Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Connector{}, err
	}
	i := s.index(ref)
	if i < 0 {
		return Connector{}, errNotFound()
	}
	return s.records[i].public(), nil
}

// Create validates and saves a new connector.
func (s *Service) Create(_ context.Context, in Input) (Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Connector{}, err
	}
	rec, err := normalize(in, record{})
	if err != nil {
		return Connector{}, err
	}
	if s.keyTaken(rec.Key, "") {
		return Connector{}, errKeyExists(rec.Key)
	}
	now := s.now().UTC()
	rec.ID = uuid.NewString()
	rec.Enabled = in.Enabled == nil || *in.Enabled
	rec.Status = StatusUnchecked
	rec.CreatedAt, rec.UpdatedAt = now, now
	next := append(slices.Clone(s.records), rec)
	if err := s.save(next); err != nil {
		return Connector{}, err
	}
	return rec.public(), nil
}

// Update replaces the definition of a connector and keeps secret values that the input leaves empty.
func (s *Service) Update(_ context.Context, ref string, in Input) (Connector, error) {
	updated, retargeted, err := s.update(ref, in)
	if retargeted != "" {
		s.cancelSignIns(retargeted)
	}
	return updated, err
}

func (s *Service) update(ref string, in Input) (updated Connector, retargeted string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Connector{}, "", err
	}
	i := s.index(ref)
	if i < 0 {
		return Connector{}, "", errNotFound()
	}
	old := s.records[i]
	if key := strings.TrimSpace(in.Key); key != "" && key != old.Key {
		return Connector{}, "", invalid("CONNECTOR_KEY_FIXED", "The name that starts each tool cannot change. Remove the connector and add it again.")
	}
	in.Key = old.Key
	rec, err := normalize(in, old)
	if err != nil {
		return Connector{}, "", err
	}
	rec.ID, rec.CreatedAt, rec.UpdatedAt = old.ID, old.CreatedAt, s.now().UTC()
	rec.Enabled = old.Enabled
	if in.Enabled != nil {
		rec.Enabled = *in.Enabled
	}
	if sameTarget(old, rec) {
		rec.Status, rec.StatusStep, rec.StatusError = old.Status, old.StatusStep, old.StatusError
		rec.Tools, rec.CheckedAt, rec.OAuth = old.Tools, old.CheckedAt, old.OAuth
	} else {
		rec.Status = StatusUnchecked
		delete(s.sources, old.ID)
		retargeted = old.ID
	}
	next := slices.Clone(s.records)
	next[i] = rec
	if err := s.save(next); err != nil {
		return Connector{}, "", err
	}
	return rec.public(), retargeted, nil
}

// SetEnabled turns a connector on or off for new sessions.
func (s *Service) SetEnabled(_ context.Context, ref string, enabled bool) (Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Connector{}, err
	}
	i := s.index(ref)
	if i < 0 {
		return Connector{}, errNotFound()
	}
	next := slices.Clone(s.records)
	next[i].Enabled, next[i].UpdatedAt = enabled, s.now().UTC()
	if err := s.save(next); err != nil {
		return Connector{}, err
	}
	return next[i].public(), nil
}

// Delete removes a connector and its secret values.
func (s *Service) Delete(_ context.Context, ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	i := s.index(ref)
	if i < 0 {
		return errNotFound()
	}
	id := s.records[i].ID
	if err := s.save(slices.Delete(slices.Clone(s.records), i, i+1)); err != nil {
		return err
	}
	delete(s.sources, id)
	for state, pending := range s.signIns {
		if pending.connectorID == id {
			pending.cancel()
			delete(s.signIns, state)
		}
	}
	return nil
}

func (s *Service) snapshot(ref string) (record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return record{}, err
	}
	i := s.index(ref)
	if i < 0 {
		return record{}, errNotFound()
	}
	return s.records[i], nil
}

func (s *Service) setStatus(id string, status Status, step, detail string) (Connector, error) {
	return s.setStatusOf(id, nil, status, step, detail, nil)
}

func (s *Service) setStatusOf(id string, probed *record, status Status, step, detail string, tools []string) (Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Connector{}, err
	}
	i := s.index(id)
	if i < 0 {
		return Connector{}, errNotFound()
	}
	if probed != nil && !sameTarget(s.records[i], *probed) {
		return s.records[i].public(), nil
	}
	if len(detail) > maxErrorBytes {
		detail = strings.ToValidUTF8(detail[:maxErrorBytes], "")
	}
	next := slices.Clone(s.records)
	rec := &next[i]
	rec.Status, rec.StatusStep, rec.StatusError, rec.CheckedAt = status, step, detail, s.now().UTC()
	if tools != nil {
		rec.Tools = tools
	}
	if err := s.save(next); err != nil {
		return Connector{}, err
	}
	return rec.public(), nil
}

func (s *Service) load() error {
	if s.loaded {
		return nil
	}
	records, err := readFile(s.path)
	if err != nil {
		return err
	}
	s.records, s.loaded = records, true
	return nil
}

func (s *Service) save(records []record) error {
	if err := writeFile(s.path, records); err != nil {
		return err
	}
	s.records = records
	return nil
}

func (s *Service) index(ref string) int {
	ref = strings.TrimSpace(ref)
	return slices.IndexFunc(s.records, func(r record) bool { return r.ID == ref || r.Key == ref })
}

func (s *Service) keyTaken(key, exceptID string) bool {
	return slices.ContainsFunc(s.records, func(r record) bool { return r.Key == key && r.ID != exceptID })
}

func (r *record) public() Connector {
	return Connector{
		ID: r.ID, Key: r.Key, Name: r.Name, PresetID: r.PresetID, Transport: r.Transport,
		URL: r.URL, Command: r.Command, Args: slices.Clone(r.Args),
		EnvKeys: slices.Sorted(maps.Keys(r.Env)), HeaderKeys: slices.Sorted(maps.Keys(r.Headers)),
		Auth: r.Auth, SignedIn: r.OAuth != nil, ProjectID: r.ProjectID, Enabled: r.Enabled,
		ProjectIDs: slices.Clone(r.ProjectIDs), ExcludedProjectIDs: slices.Clone(r.ExcludedProjectIDs),
		Status: r.Status, StatusStep: r.StatusStep, StatusError: r.StatusError, Tools: slices.Clone(r.Tools),
		CheckedAt: r.CheckedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func sameTarget(a, b record) bool {
	return a.Transport == b.Transport && a.URL == b.URL && a.Command == b.Command && slices.Equal(a.Args, b.Args) &&
		a.Auth == b.Auth && maps.Equal(a.Env, b.Env) && maps.Equal(a.Headers, b.Headers)
}

func normalize(in Input, old record) (record, error) {
	rec := record{
		Name: strings.TrimSpace(in.Name), PresetID: strings.TrimSpace(in.PresetID),
		Transport: in.Transport, Auth: in.Auth, ProjectID: strings.TrimSpace(in.ProjectID),
	}
	if in.ProjectIDs != nil && len(in.ProjectIDs) == 0 {
		return record{}, invalid("INVALID_CONNECTOR_PROJECTS", "Select at least one project")
	}
	if rec.ProjectID != "" && in.ProjectIDs != nil || in.ExcludedProjectIDs != nil && (rec.ProjectID != "" || in.ProjectIDs != nil) {
		return record{}, invalid("INVALID_CONNECTOR_PROJECTS", "Choose one project scope")
	}
	for _, ids := range [][]string{in.ProjectIDs, in.ExcludedProjectIDs} {
		for _, id := range ids {
			if id == "" || id != strings.TrimSpace(id) || id == AnyProject {
				return record{}, invalid("INVALID_CONNECTOR_PROJECTS", "Invalid project ID")
			}
		}
	}
	rec.ProjectIDs = slices.Clone(in.ProjectIDs)
	if len(in.ExcludedProjectIDs) > 0 {
		rec.ExcludedProjectIDs = slices.Clone(in.ExcludedProjectIDs)
	}
	if len(rec.ProjectIDs) == 1 {
		rec.ProjectID, rec.ProjectIDs = rec.ProjectIDs[0], nil
	}
	rec.Key = strings.TrimSpace(in.Key)
	if rec.Key == "" {
		rec.Key = importKey(rec.Name)
	}
	if rec.Name == "" {
		rec.Name = rec.Key
	}
	if !keyPattern.MatchString(rec.Key) || strings.Contains(rec.Key, "__") || reservedKeys[rec.Key] {
		return record{}, invalid("INVALID_CONNECTOR_KEY", "The key must be 1 to 32 lowercase letters, digits, hyphens or single underscores, and it cannot be \"ao\", \"import\" or \"proposals\"")
	}
	if rec.Name == "" || len(rec.Name) > maxNameBytes {
		return record{}, invalid("INVALID_CONNECTOR_NAME", "The name is required and must be at most 64 bytes")
	}
	switch rec.Transport {
	case TransportHTTP:
		return normalizeHTTP(in, old, rec)
	case TransportStdio:
		return normalizeStdio(in, old, rec)
	default:
		return record{}, invalid("INVALID_CONNECTOR_TRANSPORT", "The transport must be http or stdio")
	}
}

func normalizeHTTP(in Input, old, rec record) (record, error) {
	raw, err := restoreQuery(strings.TrimSpace(in.URL), old.URL)
	if err != nil {
		return record{}, err
	}
	if raw, err = restorePath(raw, old.URL); err != nil {
		return record{}, err
	}
	target, err := url.Parse(raw)
	if err != nil || len(raw) > maxURLBytes || target.Host == "" || target.User != nil ||
		(target.Scheme != "https" && (target.Scheme != "http" || !loopbackHost(target.Hostname()))) {
		return record{}, invalid("INVALID_CONNECTOR_URL", "The URL must be an https address, or an http address on this computer")
	}
	target.Fragment = ""
	rec.URL = target.String()
	if strings.TrimSpace(in.Command) != "" || len(in.Args) > 0 || len(in.Env) > 0 {
		return record{}, invalid("INVALID_CONNECTOR", "A server URL cannot have a command, arguments or environment values")
	}
	if rec.Auth == "" {
		rec.Auth = AuthNone
	}
	if rec.Auth != AuthNone && rec.Auth != AuthOAuth && rec.Auth != AuthHeader {
		return record{}, invalid("INVALID_CONNECTOR_AUTH", "The sign-in must be none, oauth or header")
	}
	prior, _ := url.Parse(old.URL)
	moved := old.URL != "" && (prior == nil || prior.Host != target.Host)
	stored := old.Headers
	if moved {
		stored = nil
	}
	rec.Headers, err = mergeSecrets(stored, in.Headers, headerPattern)
	if err != nil {
		return record{}, err
	}
	if in.Headers == nil && old.Auth == AuthHeader && rec.Auth != AuthHeader {
		rec.Headers = nil
	}
	if rec.Auth == AuthHeader && len(rec.Headers) == 0 {
		if moved && len(old.Headers) > 0 {
			return record{}, invalid("INVALID_CONNECTOR_HEADERS", "Type the header value again for the new server")
		}
		return record{}, invalid("INVALID_CONNECTOR_HEADERS", "Header sign-in needs at least one header with a value")
	}
	return rec, nil
}

func normalizeStdio(in Input, old, rec record) (record, error) {
	rec.Command = strings.TrimSpace(in.Command)
	if rec.Command == "" || len(rec.Command) > maxValueBytes {
		return record{}, invalid("INVALID_CONNECTOR_COMMAND", "A local command is required")
	}
	if strings.TrimSpace(in.URL) != "" || len(in.Headers) > 0 || (in.Auth != "" && in.Auth != AuthNone) {
		return record{}, invalid("INVALID_CONNECTOR", "A local command cannot have a URL, headers or a sign-in")
	}
	if len(in.Args) > maxArgs || slices.ContainsFunc(in.Args, func(arg string) bool { return len(arg) > maxValueBytes }) {
		return record{}, invalid("INVALID_CONNECTOR_ARGS", "The command has too many or too long arguments")
	}
	rec.Args, rec.Auth = slices.Clone(in.Args), AuthNone
	var err error
	rec.Env, err = mergeSecrets(old.Env, in.Env, envPattern)
	return rec, err
}

func mergeSecrets(old, in map[string]string, name *regexp.Regexp) (map[string]string, error) {
	if in == nil {
		return maps.Clone(old), nil
	}
	if len(in) > maxSecretPairs {
		return nil, invalid("INVALID_CONNECTOR_VALUES", "A connector can have at most 32 headers or environment values")
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		if !name.MatchString(key) || len(value) > maxValueBytes || strings.ContainsAny(value, "\r\n") {
			return nil, invalid("INVALID_CONNECTOR_VALUES", "A header or environment name or value is not valid: "+key)
		}
		if value == "" {
			value = old[key]
		}
		if value != "" {
			out[key] = value
		}
	}
	return out, nil
}

// MaskedURL returns raw with each value of its query hidden; the names stay.
func MaskedURL(raw string) string {
	target, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	target.Fragment, target.User = "", nil
	if target.RawQuery != "" {
		parts := strings.Split(target.RawQuery, "&")
		for i, part := range parts {
			if name, _, valued := strings.Cut(part, "="); valued {
				parts[i] = name + "=" + hiddenValue
			}
		}
		target.RawQuery = strings.Join(parts, "&")
	}
	return target.String()
}

// MaskedRemoteURL is MaskedURL for a caller on another machine. It also hides each
// path segment that looks like a secret, such as the key in /mcp/<key>/sse, so a
// server address that carries its key in the path does not leave the machine.
func MaskedRemoteURL(raw string) string {
	masked := MaskedURL(raw)
	target, err := url.Parse(masked)
	if err != nil || target.Path == "" {
		return masked
	}
	segments := strings.Split(target.EscapedPath(), "/")
	hid := false
	for i, segment := range segments {
		if secretLikeSegment(segment) {
			segments[i], hid = hiddenValue, true
		}
	}
	if !hid {
		return masked
	}
	if !setEscapedPath(target, segments) {
		return masked
	}
	return target.String()
}

// setEscapedPath gives target the path made of these already escaped segments.
func setEscapedPath(target *url.URL, segments []string) bool {
	escaped := strings.Join(segments, "/")
	plain, err := url.PathUnescape(escaped)
	if err != nil {
		return false
	}
	target.Path, target.RawPath = plain, escaped
	return true
}

// minHiddenQueryValue is the shortest query value that is looked for in other text.
const minHiddenQueryValue = 4

// hiddenParts are the parts of a server address that MaskedRemoteURL hides, in the
// escaped and the decoded form: its key-like path segments and its query values.
func hiddenParts(raw string) []string {
	target, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var parts []string
	for _, segment := range strings.Split(target.EscapedPath(), "/") {
		if secretLikeSegment(segment) {
			decoded, _ := url.PathUnescape(segment)
			parts = append(parts, segment, decoded)
		}
	}
	for _, pair := range strings.Split(target.RawQuery, "&") {
		if _, value, valued := strings.Cut(pair, "="); valued && len(value) >= minHiddenQueryValue {
			decoded, _ := url.QueryUnescape(value)
			parts = append(parts, value, decoded)
		}
	}
	return slices.DeleteFunc(parts, func(part string) bool { return part == "" })
}

// HideInText hides, wherever they appear in text, the parts of the server address raw
// that MaskedRemoteURL hides. Use it on a message that a caller on another machine reads.
func HideInText(text, raw string) string {
	parts := hiddenParts(raw)
	slices.SortFunc(parts, func(a, b string) int { return len(b) - len(a) })
	for _, part := range parts {
		text = strings.ReplaceAll(text, part, hiddenValue)
	}
	return text
}

// holdsHiddenPart reports whether text, once or twice URL-decoded, carries a part of
// the address raw that MaskedRemoteURL hides.
func holdsHiddenPart(text, raw string) bool {
	forms := []string{text}
	for range 2 {
		if next, err := url.QueryUnescape(forms[len(forms)-1]); err == nil {
			forms = append(forms, next)
		}
	}
	for _, part := range hiddenParts(raw) {
		if slices.ContainsFunc(forms, func(form string) bool { return strings.Contains(form, part) }) {
			return true
		}
	}
	return false
}

// secretLikeSegment reports whether an escaped path segment reads as a key or token:
// 20 or more printable characters without a space, which include a digit or both
// letter cases. It judges the decoded text, so X%6b3p... is the same as Xk3p....
// A readable slug such as "team-workspace-integration" is not hidden.
func secretLikeSegment(escaped string) bool {
	segment, err := url.PathUnescape(escaped)
	if err != nil {
		return len(escaped) >= 20
	}
	if len(segment) < 20 {
		return false
	}
	var digit, upper, lower bool
	for _, r := range segment {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r <= ' ' || r > '~':
			return false
		}
	}
	return digit || (upper && lower)
}

// restorePath puts back the path segments that MaskedRemoteURL hid. A hidden
// segment comes back only when the server is the same and the saved segment is one
// that would have been hidden; otherwise the caller must type it again.
func restorePath(raw, old string) (string, error) {
	target, _ := url.Parse(raw)
	if target == nil || !slices.Contains(strings.Split(target.EscapedPath(), "/"), hiddenValue) {
		return raw, nil
	}
	var saved []string
	if prior, err := url.Parse(old); err == nil && old != "" && prior.Host == target.Host {
		saved = strings.Split(prior.EscapedPath(), "/")
	}
	segments := strings.Split(target.EscapedPath(), "/")
	for i, segment := range segments {
		if segment != hiddenValue {
			continue
		}
		if i >= len(saved) || !secretLikeSegment(saved[i]) {
			return "", invalid("INVALID_CONNECTOR_URL", "Type the hidden part of the address again")
		}
		segments[i] = saved[i]
	}
	if !setEscapedPath(target, segments) {
		return "", invalid("INVALID_CONNECTOR_URL", "The address could not be read")
	}
	return target.String(), nil
}

func restoreQuery(raw, old string) (string, error) {
	target, _ := url.Parse(raw)
	if target == nil || !strings.Contains(target.RawQuery, "="+hiddenValue) {
		return raw, nil
	}
	saved := map[string][]string{}
	if prior, err := url.Parse(old); err == nil && old != "" && prior.Host == target.Host {
		for _, part := range strings.Split(prior.RawQuery, "&") {
			if name, value, valued := strings.Cut(part, "="); valued {
				saved[name] = append(saved[name], value)
			}
		}
	}
	parts := strings.Split(target.RawQuery, "&")
	for i, part := range parts {
		name, value, _ := strings.Cut(part, "=")
		if value != hiddenValue {
			continue
		}
		if len(saved[name]) == 0 {
			return "", invalid("INVALID_CONNECTOR_URL", "Type the value of "+name+" in the address again")
		}
		parts[i], saved[name] = name+"="+saved[name][0], saved[name][1:]
	}
	target.RawQuery = strings.Join(parts, "&")
	return target.String(), nil
}

func safeError(err error, address string) string {
	text := err.Error()
	var failed *url.Error
	if errors.As(err, &failed) {
		text = failed.Err.Error()
	}
	if target, parseErr := url.Parse(address); parseErr == nil && target.RawQuery != "" {
		text = strings.ReplaceAll(text, "?"+target.RawQuery, "")
	}
	return text
}

// LoopbackURL reports whether raw names a server on the machine itself.
func LoopbackURL(raw string) bool {
	target, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && loopbackHost(target.Hostname())
}

func loopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func invalid(code, message string) error { return apierr.Invalid(code, message, nil) }

func errNotFound() error { return apierr.NotFound("CONNECTOR_NOT_FOUND", "Unknown connector") }

func errKeyExists(key string) error {
	return apierr.Conflict("CONNECTOR_KEY_EXISTS", "A connector with the key "+key+" already exists", nil)
}
