package thalovant

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// This file closes the gaps the String methods leave. A type with only String
// still prints its fields for %#v, for verbs a Stringer is not asked about (%d,
// which writes a string field as "%!d(string=...)"), and under log/slog's JSON
// handler. Format answers every verb, GoString answers %#v, and LogValue
// answers slog, so no fmt verb or logger prints a secret from these types.
// json.Marshal of Identity and MqttBrokerCredentials is unchanged: it is the
// identity-file and wire form and must keep the real values. LogValue therefore
// protects an Identity logged as a direct slog attribute only: one nested in a
// map, a slice or a struct is encoded by slog.JSONHandler with encoding/json
// and keeps its secrets, so do not log such containers. The same goes for the
// other types here, BootstrapIdentityResult excepted, and for a struct of the
// caller's that holds one in an unexported field: fmt may not call methods
// there and prints the fields. Identity.Summary() is safe in any container.

// writeRedacted writes plain for every verb, quoted for %q, and goSyntax for %#v.
func writeRedacted(state fmt.State, verb rune, plain string, goSyntax string) {
	switch {
	case verb == 'v' && state.Flag('#'):
		_, _ = io.WriteString(state, goSyntax)
	case verb == 'q':
		_, _ = io.WriteString(state, strconv.Quote(plain))
	default:
		_, _ = io.WriteString(state, plain)
	}
}

// urlPrefix is what precedes a URL's authority: after any leading whitespace,
// "scheme:" and one or more slashes or backslashes, or "//" with no scheme.
var urlPrefix = regexp.MustCompile(`^[ \t\r\n]*(?:([A-Za-z][A-Za-z0-9+.-]*):[/\\]*|//)`)

// redactURLUserinfo strips user:password@ from a string that is a URL carrying
// it, for display, and nothing else.
//
// Only the userinfo is cut out of the authority (everything up to its last
// "@"), so the host is kept as written: an IPv6 address keeps its brackets,
// and a port that is no number, or an empty host, does not make the value
// unparseable and so unredacted ("user:pw@:8443" loses "user:pw@" too). The
// path, the query and the fragment are kept as written. A URL has a scheme or
// is a scheme-less "//" reference; any other string, and a URL with no
// userinfo, is returned exactly as it was given, so a credential-free URL
// keeps its spelling (no trailing-slash churn). It matches
// thalovant-python-sdk 0.14.2's _redact_credentials. A backslash ends the
// authority only for a special scheme (http, https, ws, wss, ftp, file, or none
// written); for any other ("mqtt://user:pw\@host") it is part of the userinfo.
// A copy without tabs and newlines is read too, as the WHATWG URL parser drops
// them; it only locates the credentials, and the cut is made in the original
// text, so the rest stays as written.
func redactURLUserinfo(value string) string {
	if from, to, ok := userinfoSpan(value); ok {
		return value[:from] + value[to:]
	}
	// The WHATWG URL parser drops every tab and newline, so "ht\ttps://user:pw@host"
	// is a URL with userinfo there: read the copy without them too, and cut
	// from the original.
	if !strings.ContainsAny(value, "\t\n\r") {
		return value
	}
	var squeezed strings.Builder
	origin := make([]int, 0, len(value)+1)
	for at := 0; at < len(value); at++ {
		if c := value[at]; c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		squeezed.WriteByte(value[at])
		origin = append(origin, at)
	}
	origin = append(origin, len(value))
	if from, to, ok := userinfoSpan(squeezed.String()); ok {
		return value[:origin[from]] + value[origin[to]:]
	}
	return value
}

// specialSchemes end their authority at a backslash, as the URL standard has it.
var specialSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "ftp": true, "file": true}

// userinfoSpan is the byte range of the "user:password@" of value's authority,
// from the authority's start to just after its last "@". "/", "?" and "#" end
// the authority for every scheme; a backslash only for a special one.
func userinfoSpan(value string) (from, to int, ok bool) {
	match := urlPrefix.FindStringSubmatch(value)
	if match == nil {
		return 0, 0, false
	}
	special := match[1] == "" || specialSchemes[strings.ToLower(match[1])]
	// A special scheme needs no slash ("https:user:pw@host" is "https://user:pw@host"
	// to a URL reader); any other scheme needs at least one slash or backslash.
	if !special && strings.HasSuffix(match[0], ":") {
		return 0, 0, false
	}
	start := len(match[0])
	end := start
	for end < len(value) {
		c := value[end]
		if c == '/' || c == '?' || c == '#' || (special && c == '\\') {
			break
		}
		end++
	}
	at := strings.LastIndex(value[start:end], "@")
	if at < 0 {
		return 0, 0, false
	}
	return start, start + at + 1, true
}

// secretKeyMarkers are what a metadata key contains when it names a secret, the
// same list as the Python SDK's. The caller and the API choose the keys.
var secretKeyMarkers = []string{
	"password", "passwd", "secret", "token", "credential", "authorization",
	"apikey", "accesskey", "cryptokey", "privatekey", "sessionkey",
}

// isSecretMetadataKey reads key without case and punctuation, so "API-Key",
// "api_key" and "apiKey" are one name.
func isSecretMetadataKey(key string) bool {
	plain := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToLower(key))
	for _, marker := range secretKeyMarkers {
		if strings.Contains(plain, marker) {
			return true
		}
	}
	return false
}

// redactAuthorizationState replaces the state query parameter of an
// authorization URL, which carries the attempt's state, for display.
func redactAuthorizationState(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return value
	}
	query := parsed.Query()
	if !query.Has("state") {
		return value
	}
	query.Set("state", secretPlaceholder)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// GoString keeps %#v from printing the access key, the password or the broker
// credentials.
func (i Identity) GoString() string { return "thalovant." + i.String() }

// Format redacts the secrets under every fmt verb.
func (i Identity) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, i.String(), i.GoString())
}

// LogValue makes log/slog record the redacted form, never the secrets.
func (i Identity) LogValue() slog.Value { return slog.StringValue(i.String()) }

// GoString keeps %#v from printing the broker username and password.
func (m MqttBrokerCredentials) GoString() string { return "thalovant." + m.String() }

// Format redacts the broker credentials under every fmt verb.
func (m MqttBrokerCredentials) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, m.String(), m.GoString())
}

// LogValue makes log/slog record the redacted form, never the secrets.
func (m MqttBrokerCredentials) LogValue() slog.Value { return slog.StringValue(m.String()) }

// GoString keeps %#v from printing the bearer token.
func (c ControlPlane) GoString() string { return "thalovant." + c.String() }

// Format redacts the access token under every fmt verb.
func (c ControlPlane) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, c.String(), c.GoString())
}

// LogValue makes log/slog record the redacted form, never the token.
func (c ControlPlane) LogValue() slog.Value { return slog.StringValue(c.String()) }

// Format redacts the access token under every fmt verb.
func (t APIToken) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, t.String(), t.GoString())
}

// LogValue makes log/slog record the redacted form, never the token.
func (t APIToken) LogValue() slog.Value { return slog.StringValue(t.String()) }

// Format redacts the device code under every fmt verb.
func (a DeviceAuthorization) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, a.String(), a.GoString())
}

// LogValue makes log/slog record the redacted form, never the device code.
func (a DeviceAuthorization) LogValue() slog.Value { return slog.StringValue(a.String()) }

// String renders the sign-in attempt with the state and the PKCE verifier
// redacted.
func (s NativeSignIn) String() string {
	return fmt.Sprintf("NativeSignIn{AuthorizationURL:%q State:%s Verifier:%s RedirectURI:%q}",
		redactAuthorizationState(s.AuthorizationURL), redactSecret(s.State), redactSecret(s.Verifier), s.RedirectURI)
}

// GoString keeps %#v from printing the state and the verifier.
func (s NativeSignIn) GoString() string { return "thalovant." + s.String() }

// Format redacts the state and the verifier under every fmt verb.
func (s NativeSignIn) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, s.String(), s.GoString())
}

// LogValue makes log/slog record the redacted form, never the verifier.
func (s NativeSignIn) LogValue() slog.Value { return slog.StringValue(s.String()) }

// String renders the options with the auth token and claims redacted.
func (o ClientContextOptions) String() string {
	claims := ""
	if len(o.AuthClaims) > 0 {
		claims = secretPlaceholder
	}
	return fmt.Sprintf("ClientContextOptions{UserID:%q UserName:%q AuthToken:%s AuthProvider:%q AuthClaims:%s Roles:%q Platform:%q Source:%q Destination:%q Channel:%q DeviceID:%q Locale:%q SessionID:%q}",
		o.UserID, o.UserName, redactSecret(o.AuthToken), o.AuthProvider, claims, o.Roles,
		o.Platform, o.Source, o.Destination, o.Channel, o.DeviceID, o.Locale, o.SessionID)
}

// GoString keeps %#v from printing the auth token and claims.
func (o ClientContextOptions) GoString() string { return "thalovant." + o.String() }

// Format redacts the auth token under every fmt verb.
func (o ClientContextOptions) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, o.String(), o.GoString())
}

// LogValue makes log/slog record the redacted form, never the token.
func (o ClientContextOptions) LogValue() slog.Value { return slog.StringValue(o.String()) }

// String renders the result with the identity's secrets and the freshly minted
// secrets inside the raw hub and client answers redacted (the client answer
// carries initial_identify and the spec's apiKey and password).
func (r BootstrapIdentityResult) String() string {
	endpoint := "<nil>"
	if r.Endpoint != nil {
		endpoint = fmt.Sprintf("{Protocol:%s Endpoint:%q}", r.Endpoint.Protocol, redactURLUserinfo(r.Endpoint.Endpoint))
	}
	operation := "<nil>"
	if r.Operation != nil {
		operation = fmt.Sprintf("{ID:%q Kind:%q Status:%q}", r.Operation.ID, r.Operation.Kind, r.Operation.Status)
	}
	return fmt.Sprintf("BootstrapIdentityResult{Identity:%s Hub:%v Client:%v Endpoint:%s Operation:%s Replayed:%t}",
		r.Identity.String(), redactBootstrapSecrets(r.Hub), redactBootstrapSecrets(r.Client), endpoint, operation, r.Replayed)
}

// GoString keeps %#v from printing the identity and the raw client answer.
func (r BootstrapIdentityResult) GoString() string { return "thalovant." + r.String() }

// Format redacts the secrets under every fmt verb.
func (r BootstrapIdentityResult) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, r.String(), r.GoString())
}

// LogValue makes log/slog record the redacted form, never the secrets.
func (r BootstrapIdentityResult) LogValue() slog.Value { return slog.StringValue(r.String()) }

// MarshalJSON encodes Summary(false): the identity without its secrets and the
// hub and client answers with the minted secrets replaced. Keep the secrets with
// json.Marshal(result.Identity), which is the identity-file form.
func (r BootstrapIdentityResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.Summary(false))
}
