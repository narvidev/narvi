// Package agentconfig is the configuration an organization keeps for the
// agents its sessions run, whatever runtime runs them (technical plan
// §27.2, docs/DECISIONS.md "The configuration documents on pi"): the MCP
// servers an agent may call and extra instructions appended to its own,
// one document at the global scope and one per environment.
//
// The document's shape is closed: a top-level object holding mcpServers,
// instructions, or both, and nothing else, each server a command (a local
// program speaking MCP over stdin and stdout: command, args, env,
// secretEnv) or a url (an MCP server over HTTP: url, headers,
// secretHeaders). Parse refuses any other key, at every level, naming where
// it is, so a setting no runtime of Narvi's delivers is never stored as if
// it were. Every value is literal: no runtime's substitution syntax applies
// to it (`{env:NAME}`, `${NAME}` and `!cmd` mean those characters), and the
// delivery to a runtime escapes what that runtime would read otherwise; a
// command or an argument starting with `~`, which a runtime reads as a home
// directory and no escape keeps, is refused. A value that is a credential
// is not written in the document: secretEnv and secretHeaders name the
// sandbox secret (§27.1) it is read from at delivery, so the document holds
// the secret's name and never its value (docs/DECISIONS.md "Where an MCP
// server's credential comes from"), and secretHeaders are sent only over
// https, or http to loopback.
//
// No I/O, no clock, no randomness (§11): Parse reads bytes it is given.
package agentconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/narvidev/narvi/internal/domain/sandboxsecret"
)

// The document's bounds. A document is a handful of servers and a few
// paragraphs of instructions in every case this is for; the bounds keep
// one that is not from reaching every agent's start.
const (
	// MaxDocumentBytes bounds the document as sent.
	MaxDocumentBytes = 256 << 10
	// MaxServers bounds mcpServers' entries.
	MaxServers = 32
	// MaxServerNameLength bounds a server's name.
	MaxServerNameLength = 64
	// MaxArgs bounds a command server's args.
	MaxArgs = 64
	// MaxPairs bounds each of a server's env, secretEnv, headers and
	// secretHeaders.
	MaxPairs = 64
	// MaxValueBytes bounds a command, an argument, an env or header value,
	// a secret reference's secret and prefix, and a url.
	MaxValueBytes = 4 << 10
	// MaxInstructions bounds instructions' entries.
	MaxInstructions = 32
	// MaxInstructionBytes bounds one entry of instructions.
	MaxInstructionBytes = 64 << 10
)

// The document's top-level keys, a server's and a secret reference's, as
// the wire names them.
const (
	keyMCPServers    = "mcpServers"
	keyInstructions  = "instructions"
	keyCommand       = "command"
	keyArgs          = "args"
	keyEnv           = "env"
	keySecretEnv     = "secretEnv"
	keyURL           = "url"
	keyHeaders       = "headers"
	keySecretHeaders = "secretHeaders"
	keySecret        = "secret"
	keyPrefix        = "prefix"
)

// Document is one scope's configuration. An empty Document configures
// nothing.
type Document struct {
	// MCPServers maps a server's name to the server.
	MCPServers map[string]MCPServer `json:"mcpServers,omitempty"`
	// Instructions are texts appended to the agent's instructions, in
	// order.
	Instructions []string `json:"instructions,omitempty"`
}

// MCPServer is one MCP server: a command (Command set, with Args, Env and
// SecretEnv) or a url (URL set, with Headers and SecretHeaders), never
// both. A name is in Env or in SecretEnv, never both; a header in Headers
// or in SecretHeaders, never both, whatever its case.
type MCPServer struct {
	// Command is the one executable a command server runs, never a shell
	// command line: its arguments are Args.
	Command string `json:"command,omitempty"`
	// Args are the command's arguments.
	Args []string `json:"args,omitempty"`
	// Env is added to the command's environment, each value literal.
	Env map[string]string `json:"env,omitempty"`
	// SecretEnv is added to the command's environment too, each value a
	// sandbox secret's, read at delivery.
	SecretEnv map[string]SecretRef `json:"secretEnv,omitempty"`
	// URL is a url server's endpoint, http or https.
	URL string `json:"url,omitempty"`
	// Headers are sent with every request to a url server, each value
	// literal.
	Headers map[string]string `json:"headers,omitempty"`
	// SecretHeaders are sent with every request too, each value a sandbox
	// secret's, read at delivery.
	SecretHeaders map[string]SecretRef `json:"secretHeaders,omitempty"`
}

// SecretRef is a value read from a sandbox secret at delivery: the value
// is Prefix, a literal, then the secret's value. The secret is the one the
// session's commands see under that name (§27.1's resolution: repository,
// then environment, then global), so the document never holds it.
type SecretRef struct {
	// Secret is the sandbox secret's name.
	Secret string `json:"secret"`
	// Prefix comes before the secret's value: `Bearer ` for an
	// Authorization header whose secret holds the token alone.
	Prefix string `json:"prefix,omitempty"`
}

// Resolve is r's value given secrets, the session's sandbox secrets by
// name; false when secrets holds none under r's name.
func (r SecretRef) Resolve(secrets map[string]string) (string, bool) {
	value, ok := secrets[r.Secret]
	if !ok {
		return "", false
	}
	return r.Prefix + value, true
}

// Kind is a server's transport.
type Kind string

// The two kinds of server.
const (
	KindCommand Kind = "command"
	KindURL     Kind = "url"
)

// Kind is s's transport.
func (s MCPServer) Kind() Kind {
	if s.URL != "" {
		return KindURL
	}
	return KindCommand
}

// Merge is the document a session is configured by, global's then
// environment's: every server of both, an environment server replacing
// global's of the same name (- and _ read alike, as Parse reads them), and
// global's instructions before environment's. It shares no map or slice
// with either.
func Merge(global, environment Document) Document {
	var out Document
	if n := len(global.MCPServers) + len(environment.MCPServers); n > 0 {
		out.MCPServers = make(map[string]MCPServer, n)
		replaced := make(map[string]bool, len(environment.MCPServers))
		for name := range environment.MCPServers {
			replaced[foldName(name)] = true
		}
		for name, server := range global.MCPServers {
			if !replaced[foldName(name)] {
				out.MCPServers[name] = server.clone()
			}
		}
		for name, server := range environment.MCPServers {
			out.MCPServers[name] = server.clone()
		}
	}
	if n := len(global.Instructions) + len(environment.Instructions); n > 0 {
		out.Instructions = make([]string, 0, n)
		out.Instructions = append(append(out.Instructions, global.Instructions...), environment.Instructions...)
	}
	return out
}

// clone is a copy of s sharing no map or slice with it.
func (s MCPServer) clone() MCPServer {
	c := s
	c.Args = cloneSlice(s.Args)
	c.Env = cloneMap(s.Env)
	c.SecretEnv = cloneMap(s.SecretEnv)
	c.Headers = cloneMap(s.Headers)
	c.SecretHeaders = cloneMap(s.SecretHeaders)
	return c
}

func cloneSlice(s []string) []string {
	if s == nil {
		return nil
	}
	return append(make([]string, 0, len(s)), s...)
}

func cloneMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	c := make(map[string]V, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// foldName is a server's name as a runtime may read it: - and _ alike.
func foldName(name string) string { return strings.ReplaceAll(name, "-", "_") }

// ServerNames are d's server names, sorted.
func (d Document) ServerNames() []string {
	names := make([]string, 0, len(d.MCPServers))
	for name := range d.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Encode is d's stored form: compact JSON, map keys sorted, empty members
// left out.
func (d Document) Encode() ([]byte, error) {
	return json.Marshal(d)
}

// Error is a document Parse refuses: Where names the place (`mcpServers.
// github.url`, or empty for the document itself), Why what is wrong there.
type Error struct {
	Where string
	Why   string
}

func (e *Error) Error() string {
	if e.Where == "" {
		return e.Why
	}
	return e.Where + ": " + e.Why
}

func refuse(where, format string, args ...any) error {
	return &Error{Where: where, Why: fmt.Sprintf(format, args...)}
}

// serverName is the names a server may have: lowercase letters and digits,
// runs of them joined by single `-` or `_`.
var serverName = regexp.MustCompile(`^[a-z0-9]+([-_][a-z0-9]+)*$`)

// ValidServerName reports whether name is one a server may have: what
// Parse accepts as a key of mcpServers.
func ValidServerName(name string) bool {
	return len(name) <= MaxServerNameLength && serverName.MatchString(name)
}

// envName is the names an env entry may have.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// headerName is the names a header may have: an HTTP token.
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// Parse reads raw, a document to store, as one of the closed shape and
// returns it, or an *Error naming the first place it is not one.
func Parse(raw []byte) (Document, error) {
	return parse(raw, sandboxsecret.ValidateName)
}

// ParseStored reads raw, a document Parse accepted when it was stored, as
// Parse does but for one rule: a secret reference may name a variable
// reserved since (§27.1: a provider that joins the credential table takes
// its key variable with it). No session holds a sandbox secret under such a
// name, so the delivery leaves that one server out, as for any secret a
// session does not have, rather than the whole document; and Settings still
// shows the document, to be corrected.
func ParseStored(raw []byte) (Document, error) {
	return parse(raw, sandboxsecret.ValidateShape)
}

// parse reads raw as a document whose secret references name what
// secretName accepts.
func parse(raw []byte, secretName func(string) error) (Document, error) {
	if len(raw) > MaxDocumentBytes {
		return Document{}, refuse("", "the document is %d bytes, over the %d a document may hold", len(raw), MaxDocumentBytes)
	}
	top, err := object(raw, "")
	if err != nil {
		return Document{}, err
	}
	var doc Document
	for _, key := range sortedKeys(top) {
		switch key {
		case keyMCPServers:
			servers, err := parseServers(top[key], secretName)
			if err != nil {
				return Document{}, err
			}
			doc.MCPServers = servers
		case keyInstructions:
			instructions, err := parseInstructions(top[key])
			if err != nil {
				return Document{}, err
			}
			doc.Instructions = instructions
		default:
			return Document{}, refuse("", "unknown key %q: a document holds %s and %s only", key, keyMCPServers, keyInstructions)
		}
	}
	return doc, nil
}

func parseServers(raw json.RawMessage, secretName func(string) error) (map[string]MCPServer, error) {
	entries, err := object(raw, keyMCPServers)
	if err != nil {
		return nil, err
	}
	if len(entries) > MaxServers {
		return nil, refuse(keyMCPServers, "%d servers, over the %d a document may name", len(entries), MaxServers)
	}
	servers := make(map[string]MCPServer, len(entries))
	seen := make(map[string]string, len(entries))
	for _, name := range sortedKeys(entries) {
		where := keyMCPServers + "." + name
		if !ValidServerName(name) {
			return nil, refuse(where, "a server's name is lowercase letters and digits, joined by single - or _, at most %d characters", MaxServerNameLength)
		}
		// A runtime may read - and _ alike in a server's name (pi does),
		// so two names differing only there would name one server.
		folded := foldName(name)
		if other, ok := seen[folded]; ok {
			return nil, refuse(where, "names the same server as %q (- and _ are read alike in a server's name)", other)
		}
		seen[folded] = name
		server, err := parseServer(entries[name], where, secretName)
		if err != nil {
			return nil, err
		}
		servers[name] = server
	}
	return servers, nil
}

func parseServer(raw json.RawMessage, where string, secretName func(string) error) (MCPServer, error) {
	fields, err := object(raw, where)
	if err != nil {
		return MCPServer{}, err
	}
	_, hasCommand := fields[keyCommand]
	_, hasURL := fields[keyURL]
	switch {
	case hasCommand && hasURL:
		return MCPServer{}, refuse(where, "a server is a command or a url, not both")
	case !hasCommand && !hasURL:
		return MCPServer{}, refuse(where, "a server names its command or its url")
	}
	var server MCPServer
	for _, key := range sortedKeys(fields) {
		at := where + "." + key
		value := fields[key]
		switch {
		case key == keyCommand:
			server.Command, err = parseCommand(value, at)
		case key == keyArgs && hasCommand:
			server.Args, err = parseArgs(value, at)
		case key == keyEnv && hasCommand:
			server.Env, err = parsePairs(value, at, envNameRule, envName)
		case key == keySecretEnv && hasCommand:
			server.SecretEnv, err = parseSecretRefs(value, at, envNameRule, envName, secretName)
		case key == keyURL:
			server.URL, err = parseURL(value, at)
		case key == keyHeaders && hasURL:
			server.Headers, err = parsePairs(value, at, headerNameRule, headerName)
		case key == keySecretHeaders && hasURL:
			server.SecretHeaders, err = parseSecretRefs(value, at, headerNameRule, headerName, secretName)
		case key == keyArgs || key == keyEnv || key == keySecretEnv:
			err = refuse(at, "a url server takes %s and %s only", keyHeaders, keySecretHeaders)
		case key == keyHeaders || key == keySecretHeaders:
			err = refuse(at, "a command server takes %s, %s and %s only", keyArgs, keyEnv, keySecretEnv)
		default:
			err = refuse(where, "unknown key %q: a command server holds %s, %s, %s and %s, a url server %s, %s and %s",
				key, keyCommand, keyArgs, keyEnv, keySecretEnv, keyURL, keyHeaders, keySecretHeaders)
		}
		if err != nil {
			return MCPServer{}, err
		}
	}
	for name := range server.SecretEnv {
		if _, ok := server.Env[name]; ok {
			return MCPServer{}, refuse(where+"."+keySecretEnv+"."+name, "is in %s too: a variable's value is literal or a secret's, not both", keyEnv)
		}
	}
	literal := make(map[string]bool, len(server.Headers))
	for name := range server.Headers {
		literal[strings.ToLower(name)] = true
	}
	for name := range server.SecretHeaders {
		if literal[strings.ToLower(name)] {
			return MCPServer{}, refuse(where+"."+keySecretHeaders+"."+name, "is in %s too, whatever the case: a header's value is literal or a secret's, not both", keyHeaders)
		}
	}
	if len(server.SecretHeaders) > 0 && !private(server.URL) {
		return MCPServer{}, refuse(where+"."+keySecretHeaders, "would cross the network in clear: a url server given a secret is https, or http on loopback")
	}
	return server, nil
}

// private reports whether a request to rawURL, one parseURL accepted, is
// read by no one on the way: https, or http to a loopback host (localhost,
// 127.0.0.0/8, ::1).
func private(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// The rules a name in env or secretEnv, and one in headers or
// secretHeaders, follow, as a refusal states them.
const (
	envNameRule    = "an env name is letters, digits and _, not starting with a digit"
	headerNameRule = "a header name is an HTTP token"
)

// parseSecretRefs reads raw as an object of secret references by name,
// each name valid, each reference an object holding secret (a sandbox
// secret's name, as secretName accepts one) and, optionally, prefix (one
// line), and nothing else. Whether the secret exists is not asked: it is read at
// delivery, where one missing is reported then.
func parseSecretRefs(raw json.RawMessage, where, nameRule string, valid *regexp.Regexp, secretName func(string) error) (map[string]SecretRef, error) {
	entries, err := object(raw, where)
	if err != nil {
		return nil, err
	}
	if len(entries) > MaxPairs {
		return nil, refuse(where, "%d entries, over the %d a server may take", len(entries), MaxPairs)
	}
	refs := make(map[string]SecretRef, len(entries))
	for _, name := range sortedKeys(entries) {
		at := where + "." + name
		if !valid.MatchString(name) {
			return nil, refuse(at, "%s", nameRule)
		}
		fields, err := object(entries[name], at)
		if err != nil {
			return nil, err
		}
		if _, ok := fields[keySecret]; !ok {
			return nil, refuse(at, "names its %s", keySecret)
		}
		var ref SecretRef
		for _, key := range sortedKeys(fields) {
			switch key {
			case keySecret:
				ref.Secret, err = line(fields[key], at+"."+key)
				if err == nil {
					if verr := secretName(ref.Secret); verr != nil {
						err = refuse(at+"."+key, "is not a sandbox secret's name: %v", verr)
					}
				}
			case keyPrefix:
				ref.Prefix, err = line(fields[key], at+"."+key)
			default:
				err = refuse(at, "unknown key %q: a secret reference holds %s and %s only", key, keySecret, keyPrefix)
			}
			if err != nil {
				return nil, err
			}
		}
		refs[name] = ref
	}
	return refs, nil
}

func parseCommand(raw json.RawMessage, where string) (string, error) {
	command, err := line(raw, where)
	if err != nil {
		return "", err
	}
	if command == "" {
		return "", refuse(where, "is empty")
	}
	if strings.IndexFunc(command, unicode.IsSpace) >= 0 {
		return "", refuse(where, "names one executable, never a command line: its arguments go in %s", keyArgs)
	}
	if err := literalPath(command, where); err != nil {
		return "", err
	}
	return command, nil
}

// literalPath refuses a command or an argument starting with ~: a runtime
// reads it as a home directory (pi replaces `~` and `~/` with its own,
// not the server's), and every value is literal, so the path is written
// whole.
func literalPath(value, where string) error {
	if strings.HasPrefix(value, "~") {
		return refuse(where, "starts with ~, which a runtime would read as a home directory: every value is literal, so write the absolute path")
	}
	return nil
}

func parseArgs(raw json.RawMessage, where string) ([]string, error) {
	items, err := array(raw, where)
	if err != nil {
		return nil, err
	}
	if len(items) > MaxArgs {
		return nil, refuse(where, "%d arguments, over the %d a server may take", len(items), MaxArgs)
	}
	args := make([]string, 0, len(items))
	for i, item := range items {
		at := fmt.Sprintf("%s[%d]", where, i)
		arg, err := line(item, at)
		if err != nil {
			return nil, err
		}
		if err := literalPath(arg, at); err != nil {
			return nil, err
		}
		args = append(args, arg)
	}
	return args, nil
}

func parsePairs(raw json.RawMessage, where, nameRule string, valid *regexp.Regexp) (map[string]string, error) {
	entries, err := object(raw, where)
	if err != nil {
		return nil, err
	}
	if len(entries) > MaxPairs {
		return nil, refuse(where, "%d entries, over the %d a server may take", len(entries), MaxPairs)
	}
	pairs := make(map[string]string, len(entries))
	for _, name := range sortedKeys(entries) {
		at := where + "." + name
		if !valid.MatchString(name) {
			return nil, refuse(at, "%s", nameRule)
		}
		value, err := line(entries[name], at)
		if err != nil {
			return nil, err
		}
		pairs[name] = value
	}
	return pairs, nil
}

func parseURL(raw json.RawMessage, where string) (string, error) {
	value, err := line(raw, where)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return "", refuse(where, "is an absolute http or https URL")
	}
	if u.User != nil {
		return "", refuse(where, "carries no credentials: a server's credential goes in %s", keyHeaders)
	}
	return value, nil
}

func parseInstructions(raw json.RawMessage) ([]string, error) {
	items, err := array(raw, keyInstructions)
	if err != nil {
		return nil, err
	}
	if len(items) > MaxInstructions {
		return nil, refuse(keyInstructions, "%d entries, over the %d a document may hold", len(items), MaxInstructions)
	}
	instructions := make([]string, 0, len(items))
	for i, item := range items {
		where := fmt.Sprintf("%s[%d]", keyInstructions, i)
		instruction, err := text(item, where, MaxInstructionBytes, true)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(instruction) == "" {
			return nil, refuse(where, "is empty")
		}
		instructions = append(instructions, instruction)
	}
	return instructions, nil
}

// object reads raw as a JSON object, refusing any other value (null
// included), and returns its members.
func object(raw json.RawMessage, where string) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if first(raw) != '{' || json.Unmarshal(raw, &members) != nil {
		if where == "" {
			return nil, refuse("", "the document is a JSON object")
		}
		return nil, refuse(where, "is a JSON object")
	}
	return members, nil
}

// array reads raw as a JSON array, refusing any other value (null
// included), and returns its items.
func array(raw json.RawMessage, where string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if first(raw) != '[' || json.Unmarshal(raw, &items) != nil {
		return nil, refuse(where, "is a JSON array")
	}
	return items, nil
}

// line reads raw as a one-line string: a command, an argument, an env or
// header value, a url. A line break there would split a header in two.
func line(raw json.RawMessage, where string) (string, error) {
	return text(raw, where, MaxValueBytes, false)
}

// text reads raw as a JSON string of at most limit bytes holding no control
// character, but line breaks and tabs where multiline allows them.
func text(raw json.RawMessage, where string, limit int, multiline bool) (string, error) {
	var s string
	if first(raw) != '"' || json.Unmarshal(raw, &s) != nil {
		return "", refuse(where, "is a string")
	}
	if len(s) > limit {
		return "", refuse(where, "is %d bytes, over the %d it may hold", len(s), limit)
	}
	allowed := func(r rune) bool { return multiline && (r == '\n' || r == '\r' || r == '\t') }
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !allowed(r) }) {
		if multiline {
			return "", refuse(where, "holds a control character other than a line break or a tab")
		}
		return "", refuse(where, "holds a control character, a line break included")
	}
	return s, nil
}

// first is raw's first byte past its leading whitespace, 0 when none.
func first(raw []byte) byte {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return 0
	}
	return trimmed[0]
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
