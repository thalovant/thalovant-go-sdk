package thalovant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	ErrIdentity   = errors.New("thalovant identity error")
	ErrConnection = errors.New("thalovant connection error")
	ErrTimeout    = errors.New("thalovant timeout")
	ErrRuntime    = errors.New("thalovant runtime error")
	ErrAPI        = errors.New("thalovant api error")
	ErrProtocol   = errors.New("thalovant unsupported protocol")

	// ErrNoReply reports that the hub finished an ask or a query and spoke
	// nothing, with no refusal and no unmatched intent: "stop", or a command
	// that only acts, ends this way. It is a kind of ErrTimeout, so
	// errors.Is(err, ErrTimeout) holds too; a hub that never said it finished
	// is a plain ErrTimeout. A HubSession keeps its link on it.
	ErrNoReply = fmt.Errorf("%w: hub finished without a speak reply", ErrTimeout)

	// ErrDeviceAccessDenied reports that the browser device sign-in request
	// was denied by the user.
	ErrDeviceAccessDenied = errors.New("thalovant device sign-in denied")
	// ErrDeviceCodeExpired reports that the device sign-in code expired
	// before it was approved.
	ErrDeviceCodeExpired = errors.New("thalovant device sign-in code expired")
	// ErrDeviceLoginPending reports that nobody has approved a device
	// sign-in yet. PollDeviceLogin returns it as a *DeviceLoginPendingError,
	// whose Interval says when to ask again.
	ErrDeviceLoginPending = errors.New("thalovant device sign-in pending")

	// ErrAuth matches an *APIError that signing in again is the way out of:
	// HTTP 401 (a token unknown, expired or revoked), 423 (a locked account),
	// or 403 whose detail is "Insufficient scopes".
	ErrAuth = errors.New("thalovant authentication refused")
	// ErrPlan matches an *APIError the account's plan refused: HTTP 402, or
	// 403 with code "plan_limit". Problem carries the plan's numbers.
	ErrPlan = errors.New("thalovant plan refused")
	// ErrAlreadyLinked matches an *APIError saying the hub already holds the
	// one link of its kind: HTTP 409 with code "home_assistant_already_linked".
	// LinkedClientID names the connection that holds it.
	ErrAlreadyLinked = errors.New("thalovant hub already linked")
	// ErrIntercomDisabled matches an *APIError with code "intercom_disabled":
	// intercom is off for the hub. It also matches the stronger cases, which
	// turning the hub's switch on cannot change: ErrIntercomUnavailable (a kid
	// hub or a public hub) and ErrIntercomPlatformDisabled (the platform's own
	// switch).
	ErrIntercomDisabled = errors.New("thalovant intercom disabled")
	// ErrIntercomUnavailable matches an *APIError with code
	// "intercom_unavailable" (HTTP 422): intercom is never available on this
	// hub, a kid hub or a public hub; APIError.Reason says which. Not
	// retryable. errors.Is(err, ErrIntercomDisabled) holds too.
	ErrIntercomUnavailable = errors.New("thalovant intercom unavailable on this hub")
	// ErrIntercomPlatformDisabled matches an *APIError with code
	// "intercom_disabled_platform" (HTTP 503): intercom is switched off for the
	// whole platform and ships that way until the operator turns it on. Nothing
	// was written, sent or spent. Show an explanation, not an error toast;
	// reads and CancelAnnouncement still work. errors.Is(err,
	// ErrIntercomDisabled) holds too.
	ErrIntercomPlatformDisabled = errors.New("thalovant intercom switched off for the platform")
	// ErrIntercomNotConfigured matches an *APIError with code
	// "intercom_not_configured" (HTTP 503): the operator has not finished
	// setting intercom up. Nothing was sent.
	ErrIntercomNotConfigured = errors.New("thalovant intercom not configured")
	// ErrUrgentScopeRequired matches an *APIError with code
	// "urgent_scope_required" (HTTP 403): an urgent announcement (and so every
	// repeat) needs the scope intercom:urgent in addition to intercom:send.
	// Nothing was spent. errors.Is(err, ErrAuth) holds too: sign in again with
	// the scope, or send a normal announcement.
	ErrUrgentScopeRequired = errors.New("thalovant urgent announcements need the intercom:urgent scope")
	// ErrUrgentBusy matches an *APIError with code "intercom_urgent_busy"
	// (HTTP 429): the urgent pool is full. APIError.UrgentScope says which
	// pool (hub or platform) and RetryAfter when to ask again. Nothing was
	// stored and no rate token was spent. errors.Is(err, ErrRateLimited) holds
	// too.
	ErrUrgentBusy = errors.New("thalovant urgent announcements are busy")
	// ErrSkillNotInstalled matches an *APIError with code
	// "skill_not_installed" (HTTP 409): an urgent announcement on a hub whose
	// runtime has no active Intercom skill. Nothing was sent.
	ErrSkillNotInstalled = errors.New("thalovant intercom skill not installed")
	// ErrNotASpeaker matches an *APIError with code "not_a_speaker" (HTTP
	// 422): Receive true, or a speakers target, on a connection that cannot
	// play speech. APIError.SpeakerKind names the connection kind of a refused
	// Receive; APIError.NotSpeakers lists the refused targets.
	ErrNotASpeaker = errors.New("thalovant connection cannot play speech")
	// ErrReservedName matches an *APIError with code "reserved_name" (HTTP
	// 422): a connection named like the platform's own Intercom client.
	ErrReservedName = errors.New("thalovant reserved connection name")
	// ErrHubLocked matches an *APIError with code "hub_locked" (HTTP 403): the
	// hub is locked and nothing was changed. (owner_locked and account_locked
	// are plain *APIError values with Code set.)
	ErrHubLocked = errors.New("thalovant hub locked")
	// ErrImpersonationNotAllowed matches an *APIError with code
	// "impersonation_not_allowed" (HTTP 403): an impersonated session cannot
	// announce, enable intercom or change a speaker.
	ErrImpersonationNotAllowed = errors.New("thalovant impersonated session not allowed")
	// ErrTooManyTargets matches an *APIError with code "too_many_targets"
	// (HTTP 422): all, a room or a group resolved to more than 50 speakers;
	// APIError.Matched says how many. Naming that same room or group resolves
	// to the same speakers: choose a narrower target or name at most 50.
	ErrTooManyTargets = errors.New("thalovant too many announcement targets")
	// ErrManagedClient matches an *APIError with code "managed_client" (HTTP
	// 403): the platform's own Intercom client cannot be managed, given
	// credentials or named in an access policy (APIError.RefusedClientRefs).
	ErrManagedClient = errors.New("thalovant managed connection")
	// ErrHubUnreachable matches an *APIError with code
	// "hub_unreachable": the API could not reach the hub. Whether the text
	// was spoken is not guaranteed either way (the hub may have spoken it and
	// lost the answer). The API records the attempt as a "failed"
	// announcement and names it in APIError.AnnouncementID. Do not resend
	// blindly: read that announcement first. Reusing the same IdempotencyKey
	// does not retry, it replays the stored failed record and never sends
	// again; to send the text again on purpose, use a new key.
	ErrHubUnreachable = errors.New("thalovant hub unreachable")
	// ErrNotCancellable matches an *APIError with code "not_cancellable"
	// (HTTP 409): CancelAnnouncement on an announcement that is not "sending"
	// (it completed, failed or was cancelled already).
	// APIError.AnnouncementStatus is its current status: read it instead of
	// showing an error.
	ErrNotCancellable = errors.New("thalovant announcement not cancellable")
	// ErrRateLimited matches an *APIError that is HTTP 429 (and the full
	// urgent pool, ErrUrgentBusy). RetryAfter says how long to wait.
	ErrRateLimited = errors.New("thalovant rate limited")
	// ErrUnsupportedConnectionType matches an *UnsupportedConnectionTypeError:
	// the API could not make a connection of the kind asked for.
	ErrUnsupportedConnectionType = errors.New("thalovant unsupported connection type")
	// ErrConnectionTypeUnavailable matches a link (home_assistant or connector)
	// refused on this hub (HTTP 422 connection_type_unavailable): a link is
	// made only on the caller's own hub or one Thalovant runs. APIError.Reason
	// is "hub_operated_by_another_account". It is a kind of
	// ErrUnsupportedConnectionType, so a handler for that keeps working, and
	// CreateClientIdentity returns it as a *ConnectionTypeUnavailableError.
	ErrConnectionTypeUnavailable = errors.New("thalovant connection type unavailable on this hub")
	// ErrConnectorsInvalid matches an *APIError with code "connectors_invalid"
	// (HTTP 422): a home bridge's spec.connectors is empty, repeated or names
	// an id it may not serve. APIError.Reason says which ("duplicate",
	// "own_kind", "unknown_or_malformed") and APIError.Known lists the ids a
	// bridge may serve.
	ErrConnectorsInvalid = errors.New("thalovant connectors invalid")
	// ErrOwnerOnlyBesideLink matches an *APIError (HTTP 403) with code
	// device_owner_only_beside_home_link, setup_session_owner_only_beside_home_link
	// or device_identity_owner_only_beside_home_link: only the account owner, from
	// their own session, may add a device beside a home link.
	// APIError.LinkClientID names the link.
	ErrOwnerOnlyBesideLink = errors.New("thalovant owner only beside a home link")
	// ErrHubScaleOutBreaksLinks matches an *APIError with code
	// "hub_scale_out_breaks_links" (HTTP 409): a hub that carries links does not
	// scale out. APIError.Links counts them; remove the links first.
	ErrHubScaleOutBreaksLinks = errors.New("thalovant hub scale-out breaks links")
	// ErrIdempotencyKeySpent matches an *APIError with code
	// "idempotency_key_spent" (HTTP 409): the key made something that was since
	// removed. Send the request again with a new key.
	ErrIdempotencyKeySpent = errors.New("thalovant idempotency key spent")
	// ErrPrivateHubOnly matches an *APIError with code
	// "skill_config_private_hub_only" (HTTP 422): the setting is for a private
	// hub only. APIError.Settings names them.
	ErrPrivateHubOnly = errors.New("thalovant setting is for a private hub only")
	// ErrCredentialsNotReplayed matches a *CredentialsNotReplayedError: a
	// connection create was answered from an earlier request with the same
	// Idempotency-Key, which carries no credentials.
	ErrCredentialsNotReplayed = errors.New("thalovant credentials not replayed")
	// ErrHubRefused reports that a hub turned the connection's credentials
	// away. It always travels with ErrConnection. A new connection is refused
	// until its hub admits it, so a HubSession's Run treats it as "not yet"
	// for a grace period before returning it.
	ErrHubRefused = errors.New("thalovant hub refused the credentials")
	// ErrHubKeyChanged reports that a hub's Noise static key is not the one
	// pinned for it: the hub was replaced or reinstalled, or another machine
	// answers at its address. It always travels with ErrConnection. It is not
	// a refusal, and retrying cannot change it; the pin is never replaced
	// automatically (see ForgetNoisePin).
	ErrHubKeyChanged = errors.New("thalovant hub key changed")
	// ErrClientKeyRejected reports that a hub refused this client's own Noise
	// static key: it pinned a different one for the connection. It is a
	// refusal -- errors.Is(err, ErrHubRefused) holds too, and it travels with
	// ErrConnection -- but no handshake can recover from it, so a HubSession's
	// Run returns it at once. errors.As reaches the *ClientKeyRejectedError,
	// which names the key folders.
	ErrClientKeyRejected = fmt.Errorf("%w: the hub refused this client's Noise key", ErrHubRefused)
	// ErrCleartextRefused reports a ws:// hub endpoint this SDK will not dial:
	// its host is not loopback, and the access key in the URL would travel
	// unencrypted. Nothing was sent. It is a kind of ErrConnection, so
	// errors.Is(err, ErrConnection) holds too, but it is a setting and not the
	// network: a HubSession's Run returns it at once, and a question does not
	// wait for the link. Use a wss:// endpoint, or set AllowCleartext
	// (WSSTransport, ClientOptions) on a network you trust.
	ErrCleartextRefused = fmt.Errorf("%w: refusing ws://", ErrConnection)
	// ErrAPIUnreachable reports a control-plane request that never got an
	// answer: DNS, the connection, TLS, a proxy. It always travels with ErrAPI
	// and ErrConnection, and it says nothing about what the API would have
	// answered.
	ErrAPIUnreachable = errors.New("thalovant api unreachable")
)

// The hub's codes for the three kinds of refusal that arrive as
// hive.policy.denied, each needing something different said about it.
const (
	// PolicyCodeACL is an allow-list refusal: ask whoever manages the
	// connection to allow the type; Allowed lists what it may send.
	PolicyCodeACL = "acl_disallowed_type"
	// PolicyCodeQuotaExceeded is a spent allowance: wait, or raise the
	// limit; Quota carries the numbers.
	PolicyCodeQuotaExceeded = "intent_quota_exceeded"
	// PolicyCodeBackendUnavailable is a hub whose agent bus is down, which
	// nothing the caller does will fix.
	PolicyCodeBackendUnavailable = "backend_unavailable"
)

// Quota is the numbers behind a refusal that is a spent allowance, not a
// policy. The intent-quota policy sends which counter ran out ("daily",
// "monthly"), what it allows, how much was used, and how many seconds until
// it resets. Without them a caller can only say "refused", which is what an
// app showed somebody who had simply used up the day.
type Quota struct {
	Period string
	Limit  int64
	Used   int64
	// ResetAfter is seconds until the counter resets, or 0 when the hub did
	// not say.
	ResetAfter int64
}

// PolicyDeniedError reports that the hub refused a message, the instant it
// did. The hub sends hive.policy.denied as soon as it refuses; returning this
// saves the caller a timeout and says which kind of refusal it was.
//
// It wraps ErrRuntime, so errors.Is(err, ErrRuntime) holds, and it is
// retrieved with errors.As:
//
//	var denied *thalovant.PolicyDeniedError
//	if errors.As(err, &denied) && denied.Quota != nil {
//		fmt.Println(denied.Quota.Used, "of", denied.Quota.Limit)
//	}
type PolicyDeniedError struct {
	// DeniedType is the message type the hub refused, such as
	// "recognizer_loop:utterance".
	DeniedType string
	// Code is the hub's refusal code: PolicyCodeACL,
	// PolicyCodeQuotaExceeded or PolicyCodeBackendUnavailable.
	Code string
	// Reason is the hub's human-readable explanation, when it gave one.
	Reason string
	// Allowed lists the message types the connection may publish, when the
	// hub said.
	Allowed []string
	// Quota carries the numbers behind a spent allowance; nil for any other
	// refusal.
	Quota *Quota
}

func (e *PolicyDeniedError) Error() string {
	// Advice follows the kind of refusal. Telling somebody who used up their
	// day to "allow this connection to publish recognizer_loop:utterance"
	// sent them to a settings page that could not help.
	if q := e.Quota; q != nil {
		if q.Limit == 0 && q.Used == 0 && q.ResetAfter == 0 && q.Period == "" {
			// Refused on a quota, with none of the numbers. "All questions
			// used" would be inventing one.
			return fmt.Sprintf("%v: the hub refused %q: a quota has run out.", ErrRuntime, e.DeniedType)
		}
		used := "all"
		if q.Limit > 0 {
			used = fmt.Sprintf("%d of %d", q.Used, q.Limit)
		}
		period := ""
		if q.Period != "" {
			period = " " + q.Period
		}
		resets := ""
		if q.ResetAfter > 0 {
			resets = fmt.Sprintf("; it resets in %ds", q.ResetAfter)
		}
		return fmt.Sprintf("%v: the hub refused %q: %s%s questions used%s.", ErrRuntime, e.DeniedType, used, period, resets)
	}
	if e.Code == PolicyCodeBackendUnavailable {
		detail := ""
		if e.Reason != "" {
			detail = ": " + e.Reason
		}
		return fmt.Sprintf("%v: the hub could not reach its assistant%s. Try again shortly.", ErrRuntime, detail)
	}
	detail := e.Reason
	if detail == "" {
		detail = e.Code
	}
	if detail == "" {
		detail = "refused by the hub's policy"
	}
	return fmt.Sprintf(
		"%v: the hub refused %q: %s. Allow this connection to publish %q in the dashboard's connection settings.",
		ErrRuntime, e.DeniedType, detail, e.DeniedType,
	)
}

// Unwrap makes a PolicyDeniedError match ErrRuntime under errors.Is, the same
// way the hub's other refusals do.
func (e *PolicyDeniedError) Unwrap() error {
	return ErrRuntime
}

// UnansweredError reports that the hub understood a question and has nothing
// for it. ovos.intent.unmatched (complete_intent_failure from older hubs) is
// neither a refusal nor a fault; as a bare runtime error a caller could only
// report that something failed. It wraps ErrRuntime.
type UnansweredError struct {
	// Said is the hub's own words, when it sent any.
	Said string
}

func (e *UnansweredError) Error() string {
	if e.Said != "" {
		return fmt.Sprintf("%v: %s", ErrRuntime, e.Said)
	}
	return fmt.Sprintf("%v: the hub has no skill that answers this", ErrRuntime)
}

// Unwrap makes an UnansweredError match ErrRuntime under errors.Is.
func (e *UnansweredError) Unwrap() error { return ErrRuntime }

// policyDeniedFromEvent reads a hive.policy.denied event. The policy's own
// detail rides nested under data.data (hivemind-core _send_policy_denied:
// "data": verdict.data):
//
//	{denied_type, code, reason, data: {allowed | period, limit, used, reset_after}}
func policyDeniedFromEvent(event Event) *PolicyDeniedError {
	inner := mapValue(event.Data["data"])
	// Only non-blank strings, trimmed: a number, a null or a blank in the list
	// is not a message type an operator can allow.
	var allowed []string
	for _, item := range anySlice(inner["allowed"]) {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			allowed = append(allowed, strings.TrimSpace(text))
		}
	}
	code := stringValue(event.Data["code"])
	var quota *Quota
	if code == PolicyCodeQuotaExceeded {
		period, _ := inner["period"].(string)
		quota = &Quota{
			Period:     period,
			Limit:      wholeCount(inner["limit"]),
			Used:       wholeCount(inner["used"]),
			ResetAfter: wholeCount(inner["reset_after"]),
		}
	}
	return &PolicyDeniedError{
		DeniedType: stringValue(event.Data["denied_type"]),
		Code:       code,
		Reason:     stringValue(event.Data["reason"]),
		Allowed:    allowed,
		Quota:      quota,
	}
}

// wholeCount reads a whole, non-negative count from the wire, or 0: never a
// bool, never a guess. encoding/json decodes every number in a map[string]any
// as float64, so a whole float is a count and a fractional one is not. A
// negative limit, usage or reset time is not something a policy can mean, and
// passing one through would have an app say "-1 of -5 questions used".
// maxCount is the largest whole number every JSON decoder carries exactly.
// Above it a decoder backed by a double can no longer tell one whole number
// from the next, so two SDKs would report different allowances for the same
// denial -- and a count nobody can agree on is worse than none.
const maxCount int64 = 1<<53 - 1

func wholeCount(raw any) int64 {
	value := signedCount(raw)
	if value < 0 || value > maxCount {
		return 0
	}
	return value
}

func signedCount(raw any) int64 {
	switch value := raw.(type) {
	case float64:
		// Whole, and inside what an int64 holds: 1e20 is neither a count a
		// policy can have meant nor a number this conversion can survive.
		// Exclusive at the top: math.MaxInt64 as a float64 rounds up to 1<<63,
		// which int64 cannot represent, and Go leaves that conversion's result
		// to the implementation.
		if value == math.Trunc(value) && !math.IsInf(value, 0) &&
			value >= math.MinInt64 && value < -float64(math.MinInt64) {
			return int64(value)
		}
	case int:
		return int64(value)
	case int64:
		return value
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// failureError is the typed error an ask returns for the failure event it
// ended on: a refusal, a question the hub has nothing for, and a fault need
// three different sentences, and a bare runtime error allowed only one.
func failureError(event Event) error {
	switch event.Name {
	case EventPolicyDenied:
		return policyDeniedFromEvent(event)
	case EventIntentUnmatched, EventIntentFailure:
		// What the person said: both names carry the input, and that is what a
		// caller shows. `reason` is not on these events at all, so reading it
		// left Said empty.
		return &UnansweredError{Said: strings.TrimSpace(event.Text())}
	}
	return fmt.Errorf("%w: %s", ErrRuntime, event.Name)
}

// refusalBelongsToAsk decides whether a hive.policy.denied is this ask's to
// return. A denial carrying a request id is judged by it, like any reply. The
// hub builds its denials with source and destination context only, so the
// usual one carries none and names the refused type instead: enough when this
// ask is the only utterance the client has out, a guess otherwise -- and a
// wrong guess ends a question the hub never refused. sendsInFlight counts
// fire-and-forget utterances still inside untrackedUtteranceGrace: they have
// nothing to wait on, but a refusal of one could land while this ask waits.
// The shared refusal vectors pin every case.
func refusalBelongsToAsk(requestID, ownRequestID, deniedType string, asksInFlight, queriesInFlight, sendsInFlight int) bool {
	if requestID != "" {
		return requestID == ownRequestID
	}
	return deniedType == EventRecognizerLoopUtterance && asksInFlight == 1 && queriesInFlight == 0 && sendsInFlight == 0
}

// untrackedUtteranceGrace is how long a fire-and-forget utterance counts as
// possibly still being refused. Denials come back as fast as the hub admits a
// message -- milliseconds -- so this is generous on purpose: a wrong "in
// flight" only costs an ask the deadline it always had, where a wrong "not in
// flight" ends a question the hub never refused. The shared refusal vectors
// name it (untracked_grace_seconds), so every SDK uses the same window.
const untrackedUtteranceGrace = 10 * time.Second

// APIError is a control-plane request the API answered with an error status.
// It preserves the HTTP status while continuing to match ErrAPI.
//
// Error() prints one bounded line for display, and that line can be
// shortened, so it is never where to read what the API said. That rides
// beside it: Code to branch on, ProblemDetail for the API's whole sentence,
// and Problem for every structured field of the body.
//
//	var apiErr *thalovant.APIError
//	if errors.As(err, &apiErr) && apiErr.Code == "platform_image_required" {
//		fmt.Println(apiErr.ProblemDetail)
//		fmt.Println(apiErr.Problem["allowed_images"])
//	}
//
// An APIError built as a literal with only StatusCode and Detail reads and
// prints exactly as it always did, with the other fields empty.
type APIError struct {
	// StatusCode is the HTTP status the API answered with.
	StatusCode int
	// Detail is the single line Error() prints: the body's own message
	// fields joined, whitespace-collapsed and cut at 256 runes, or a stand-in
	// such as "(no response body)" or "(server error response omitted)". It
	// never carries a value the body echoed back from the request.
	Detail string
	// Code is the body's machine-readable code, such as
	// "platform_image_required" or "plan_limit", exactly as sent; "" when the
	// body has none. It is read from the body's "code" member, or from inside
	// a "detail" member that is itself an object (FastAPI's own envelope), and
	// a code that is not a string or is only whitespace is no code.
	Code string
	// ProblemDetail is the API's whole sentence, exactly as sent: never
	// trimmed, collapsed or shortened, unlike Detail. It is the body's
	// "detail" string, else the "detail" string inside an object "detail",
	// else the body's "message", else the "message" inside an object "detail"
	// (the intercom refusals carry their sentence in "message"); "" when the
	// body has none. A "detail" sentence wins over a "message".
	ProblemDetail string
	// Problem is the whole error body decoded, when it is a JSON object: the
	// Problem+JSON document every API refusal is. A structured field is
	// reachable here without a new SDK release: refused_images,
	// allowed_images and allowed_repositories on platform_image_required;
	// resource, limit, used and plan on plan_limit. Numbers are float64, as
	// everywhere encoding/json decodes into map[string]any. nil for a body
	// that is empty, not JSON, or JSON that is not an object. It can hold
	// values the body echoed back from the request, which is why Error()
	// never prints it.
	Problem map[string]any
	// Fields names what a refusal is about: the settings or secrets a chat
	// app refused (bridge_settings_invalid, bridge_secrets_invalid, the
	// bridge_url_* codes), by name, never by value. It is read from the
	// body's "fields" list, even one that names nothing, or, when the body has
	// no such list at the top, from inside a "detail" member that is itself an
	// object; only string entries are kept. nil when the body names none.
	Fields []string
	// RetryAfter is how long the API asked the caller to wait before trying
	// again, when it said; 0 otherwise. It is read from the body's
	// retry_after_seconds (at the top, or inside a detail object), else from
	// the Retry-After header in seconds, else from RateLimit-Reset: the API's
	// own rate limiter answers a 429 in plain text with only that header.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%v: HTTP %d: %s", ErrAPI, e.StatusCode, e.Detail)
}
func (e *APIError) Unwrap() error { return ErrAPI }

// GoString keeps %#v from printing Problem, which can hold values the body
// echoed back from the request: a validation error's input is the request as
// sent. It shows the status, the code and the display line, which never
// carries an echoed value; read Problem itself when you need it.
func (e *APIError) GoString() string {
	if e == nil {
		return "(*thalovant.APIError)(nil)"
	}
	return fmt.Sprintf("&thalovant.APIError{StatusCode:%d, Code:%q, Detail:%q, RetryAfter:%s}",
		e.StatusCode, e.Code, e.Detail, e.RetryAfter)
}

// Format answers every fmt verb with the line Error() prints (%#v with
// GoString), so no verb prints Problem. Without it %d and %x walked the
// struct's fields, Problem among them, and printed what a validation error
// echoed back from the request: a person's words sent in a name or a text.
//
// It has a value receiver so that an APIError held as a value, or a value
// field of another struct, is covered too: a pointer-receiver Format is not
// in a value's method set, and fmt then walked the fields for %#v and %d. A
// nil *APIError prints "<nil>" under every verb, %#v included: fmt answers a
// nil pointer itself.
func (e APIError) Format(state fmt.State, verb rune) {
	writeRedacted(state, verb, e.Error(), e.GoString())
}

// String is the line Error() prints, for an APIError held as a value rather
// than the *APIError every call returns: fmt then prints this instead of the
// fields, Problem among them.
func (e APIError) String() string { return e.Error() }

// MarshalJSON encodes the error with the field names encoding/json always
// used, and Problem without what the body echoed back from the request: each
// validation error's "input" and "ctx" (in a "detail" or "errors" list, in
// a "detail" that is itself an object, and that object's own) is written as
// "[omitted]". A logger that
// encodes an error with encoding/json, as log/slog's JSON handler does for an
// APIError nested in a struct, a map or a slice, therefore never writes a
// person's words. Problem itself keeps the body whole: read it there.
func (e APIError) MarshalJSON() ([]byte, error) {
	type plain APIError
	shown := plain(e)
	shown.Problem = withoutEchoedInputs(e.Problem)
	return json.Marshal(shown)
}

// echoOmitted is what an echoed validation input or context is written as.
const echoOmitted = "[omitted]"

// withoutEchoedInputs copies problem with every validation error's "input" and
// "ctx" replaced by echoOmitted, in the entries of a "detail" list (FastAPI's
// own shape) and of an "errors" list (the API's Problem+JSON), and inside and
// on a "detail" that is itself an object. A validation error's input is the
// request as sent, under any key and in any shape, and its ctx can repeat it
// (a value_error's ctx.error is the validator's own sentence), so no key-name
// filter could recognise either. Every other member is the same value; the
// caller's map is never changed.
func withoutEchoedInputs(problem map[string]any) map[string]any {
	if problem == nil {
		return nil
	}
	copied := make(map[string]any, len(problem))
	for key, value := range problem {
		copied[key] = value
	}
	for _, key := range []string{"detail", "errors"} {
		switch member := problem[key].(type) {
		case []any:
			entries := make([]any, len(member))
			for i, entry := range member {
				fields, ok := entry.(map[string]any)
				if !ok {
					entries[i] = entry
					continue
				}
				clean := make(map[string]any, len(fields))
				for name, value := range fields {
					if name == "input" || name == "ctx" {
						value = echoOmitted
					}
					clean[name] = value
				}
				entries[i] = clean
			}
			copied[key] = entries
		case map[string]any:
			if key == "detail" {
				// A "detail" object can be one validation entry itself
				// (an API handler raising a single FastAPI error), so its
				// own input and ctx are omitted as well as its lists'.
				clean := withoutEchoedInputs(member)
				for _, name := range []string{"input", "ctx"} {
					if _, ok := clean[name]; ok {
						clean[name] = echoOmitted
					}
				}
				copied[key] = clean
			}
		}
	}
	return copied
}

// Is reports whether the refusal is one a caller can branch on: ErrAuth,
// ErrPlan, ErrAlreadyLinked, ErrIntercomDisabled, ErrHubUnreachable,
// ErrNotCancellable, ErrRateLimited, or one of the intercom refusals
// (ErrUrgentScopeRequired, ErrUrgentBusy, ErrSkillNotInstalled, ErrNotASpeaker,
// ErrReservedName, ErrHubLocked, ErrImpersonationNotAllowed, ErrTooManyTargets,
// ErrIntercomUnavailable, ErrIntercomPlatformDisabled, ErrIntercomNotConfigured,
// ErrManagedClient). Three of those are also a kind of an older refusal:
// ErrUrgentScopeRequired is an ErrAuth, ErrUrgentBusy an ErrRateLimited, and
// ErrIntercomUnavailable and ErrIntercomPlatformDisabled an ErrIntercomDisabled.
// They are read from the status and the body, so
// every control-plane call answers them the same way, and the error stays an
// *APIError with every field it carried:
//
//	var apiErr *thalovant.APIError
//	switch {
//	case errors.Is(err, thalovant.ErrAlreadyLinked) && errors.As(err, &apiErr):
//		fmt.Println("linked by", apiErr.LinkedClientID())
//	case errors.Is(err, thalovant.ErrPlan):
//		fmt.Println("upgrade the plan")
//	case errors.Is(err, thalovant.ErrAuth):
//		fmt.Println("sign in again")
//	}
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrAuth:
		kind := e.refusal()
		return kind == ErrAuth || kind == ErrUrgentScopeRequired
	case ErrPlan:
		return e.refusal() == ErrPlan
	case ErrAlreadyLinked:
		return e.refusal() == ErrAlreadyLinked
	case ErrUnsupportedConnectionType, ErrConnectionTypeUnavailable:
		// Only the unavailable code is a kind of ErrUnsupportedConnectionType
		// here; an unknown or ambiguous kind is told apart by
		// CreateClientIdentity, which knows what it asked for.
		return e.refusal() == ErrConnectionTypeUnavailable
	case ErrConnectorsInvalid, ErrOwnerOnlyBesideLink, ErrHubScaleOutBreaksLinks, ErrIdempotencyKeySpent, ErrPrivateHubOnly:
		return e.refusal() == target
	case ErrIntercomDisabled:
		kind := e.refusal()
		return kind == ErrIntercomDisabled || kind == ErrIntercomUnavailable || kind == ErrIntercomPlatformDisabled
	case ErrHubUnreachable:
		return e.refusal() == ErrHubUnreachable
	case ErrNotCancellable:
		return e.refusal() == ErrNotCancellable
	case ErrRateLimited:
		kind := e.refusal()
		return kind == ErrRateLimited || kind == ErrUrgentBusy
	case ErrIntercomUnavailable, ErrIntercomPlatformDisabled, ErrIntercomNotConfigured, ErrUrgentScopeRequired,
		ErrUrgentBusy, ErrSkillNotInstalled, ErrNotASpeaker, ErrReservedName, ErrHubLocked,
		ErrImpersonationNotAllowed, ErrTooManyTargets, ErrManagedClient:
		return e.refusal() == target
	}
	return false
}

// refusal is the kind of refusal the answer is, or nil for none of them. The
// rules are the parity contract's (connection-kinds-vectors.json).
func (e *APIError) refusal() error {
	// An APIError built by hand may carry only the body; read it the way
	// apiErrorFromResponse does.
	bodyCode, bodyDetail := problemFields(e.Problem)
	code, detail := firstNonEmpty(e.Code, bodyCode), firstNonEmpty(e.ProblemDetail, bodyDetail)
	intercom := intercomRefusals[code]
	switch {
	case e.StatusCode == 401 || e.StatusCode == 423 || (e.StatusCode == 403 && detail == "Insufficient scopes" && intercom == nil):
		// A token that is unknown, expired or revoked; a locked account; or a
		// token without the scope: signing in again is the way out of each. A
		// 403 that names an intercom code (ErrUrgentScopeRequired is the one
		// that is a refusal of scope) is that code's own refusal instead.
		return ErrAuth
	case e.StatusCode == 402 || (e.StatusCode == 403 && code == "plan_limit"):
		return ErrPlan
	case e.StatusCode == 409 && code == "home_assistant_already_linked":
		return ErrAlreadyLinked
	case connectionRefusals[connectionRefusalKey{e.StatusCode, code}] != nil:
		return connectionRefusals[connectionRefusalKey{e.StatusCode, code}]
	case intercom != nil:
		// The intercom codes decide by code, whatever the status.
		return intercom
	case e.StatusCode == 429:
		return ErrRateLimited
	}
	return nil
}

// The code of every refusal the connection routes gained with home links and
// home bridges. Read APIError.Code first; each code's kind is named beside it.
// A code not listed here is an ordinary *APIError.
const (
	// ConnectionCodeTypeUnavailable (422): no link on this hub; ErrConnectionTypeUnavailable.
	ConnectionCodeTypeUnavailable = "connection_type_unavailable"
	// ConnectionCodeTypeUnknown (422): the kind is not one the API creates;
	// APIError.Known lists the ones it does. An ErrUnsupportedConnectionType
	// from CreateClientIdentity.
	ConnectionCodeTypeUnknown = "connection_type_unknown"
	// ConnectionCodeTypeAmbiguous (422): connection_type and connectionType were
	// both sent and differ. An ErrUnsupportedConnectionType from CreateClientIdentity.
	ConnectionCodeTypeAmbiguous = "connection_type_ambiguous"
	// ConnectionCodeConnectorsInvalid (422): ErrConnectorsInvalid.
	ConnectionCodeConnectorsInvalid = "connectors_invalid"
	// ConnectionCodeDeviceOwnerOnly (403): ErrOwnerOnlyBesideLink.
	ConnectionCodeDeviceOwnerOnly = "device_owner_only_beside_home_link"
	// ConnectionCodeSetupSessionOwnerOnly (403): ErrOwnerOnlyBesideLink.
	ConnectionCodeSetupSessionOwnerOnly = "setup_session_owner_only_beside_home_link"
	// ConnectionCodeDeviceIdentityOwnerOnly (403): ErrOwnerOnlyBesideLink.
	ConnectionCodeDeviceIdentityOwnerOnly = "device_identity_owner_only_beside_home_link"
	// ConnectionCodeHubScaleOutBreaksLinks (409): ErrHubScaleOutBreaksLinks.
	ConnectionCodeHubScaleOutBreaksLinks = "hub_scale_out_breaks_links"
	// ConnectionCodeIdempotencyKeySpent (409): ErrIdempotencyKeySpent.
	ConnectionCodeIdempotencyKeySpent = "idempotency_key_spent"
	// ConnectionCodePrivateHubOnly (422): ErrPrivateHubOnly.
	ConnectionCodePrivateHubOnly = "skill_config_private_hub_only"
	// ConnectionCodeIdempotentReplay is not an error code: the replay.code of a
	// connection answered from an earlier request with the same key.
	ConnectionCodeIdempotentReplay = "idempotent_replay"
)

// connectionRefusalKey is a refusal's status and code.
type connectionRefusalKey struct {
	status int
	code   string
}

// connectionRefusals is the refusal kind of each connection problem, by status
// and code.
var connectionRefusals = map[connectionRefusalKey]error{
	{422, ConnectionCodeTypeUnavailable}:         ErrConnectionTypeUnavailable,
	{422, ConnectionCodeConnectorsInvalid}:       ErrConnectorsInvalid,
	{403, ConnectionCodeDeviceOwnerOnly}:         ErrOwnerOnlyBesideLink,
	{403, ConnectionCodeSetupSessionOwnerOnly}:   ErrOwnerOnlyBesideLink,
	{403, ConnectionCodeDeviceIdentityOwnerOnly}: ErrOwnerOnlyBesideLink,
	{409, ConnectionCodeHubScaleOutBreaksLinks}:  ErrHubScaleOutBreaksLinks,
	{409, ConnectionCodeIdempotencyKeySpent}:     ErrIdempotencyKeySpent,
	{422, ConnectionCodePrivateHubOnly}:          ErrPrivateHubOnly,
}

// intercomRefusals is the refusal kind of each intercom problem code.
var intercomRefusals = map[string]error{
	IntercomCodeDisabled:                ErrIntercomDisabled,
	IntercomCodeUnavailable:             ErrIntercomUnavailable,
	IntercomCodeDisabledPlatform:        ErrIntercomPlatformDisabled,
	IntercomCodeNotConfigured:           ErrIntercomNotConfigured,
	IntercomCodeUrgentScopeRequired:     ErrUrgentScopeRequired,
	IntercomCodeUrgentBusy:              ErrUrgentBusy,
	IntercomCodeSkillNotInstalled:       ErrSkillNotInstalled,
	IntercomCodeNotASpeaker:             ErrNotASpeaker,
	IntercomCodeReservedName:            ErrReservedName,
	IntercomCodeHubLocked:               ErrHubLocked,
	IntercomCodeImpersonationNotAllowed: ErrImpersonationNotAllowed,
	IntercomCodeTooManyTargets:          ErrTooManyTargets,
	IntercomCodeManagedClient:           ErrManagedClient,
	IntercomCodeHubUnreachable:          ErrHubUnreachable,
	IntercomCodeNotCancellable:          ErrNotCancellable,
}

// LinkedClientID is the connection that already holds a hub's link, named by
// an ErrAlreadyLinked refusal; "" when the answer names none. It is read from
// the body's client_id (or existing_client_id, or connection_id), at the top
// or inside a detail that is itself an object.
func (e *APIError) LinkedClientID() string {
	if e.Problem == nil {
		return ""
	}
	nested, _ := e.Problem["detail"].(map[string]any)
	for _, source := range []map[string]any{e.Problem, nested} {
		for _, key := range []string{"client_id", "existing_client_id", "connection_id"} {
			if text, ok := source[key].(string); ok && text != "" {
				return text
			}
		}
	}
	return ""
}

// problemMember is a member of the problem body, at its top or inside a
// detail that is itself an object (FastAPI's envelope); nil when absent.
func (e *APIError) problemMember(key string) any {
	if e.Problem == nil {
		return nil
	}
	nested, _ := e.Problem["detail"].(map[string]any)
	for _, source := range []map[string]any{e.Problem, nested} {
		if value, ok := source[key]; ok {
			return value
		}
	}
	return nil
}

// problemString is a non-empty string member of the problem, or "".
func (e *APIError) problemString(key string) string {
	if text, ok := e.problemMember(key).(string); ok && text != "" {
		return text
	}
	return ""
}

// problemStrings is the non-empty string entries of a list member of the
// problem; nil when it is absent or not a list.
func (e *APIError) problemStrings(key string) []string {
	list, ok := e.problemMember(key).([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}

// AnnouncementID is the announcement the API recorded for an ErrHubUnreachable
// refusal (502 hub_unreachable): read it with GetAnnouncement before sending
// again. "" when the answer names none. It is read from the body's
// announcement_id, at the top or inside a detail that is itself an object.
func (e *APIError) AnnouncementID() string { return e.problemString("announcement_id") }

// AnnouncementStatus is the current status of the announcement an
// ErrNotCancellable refusal (409 not_cancellable) names: completed, partial,
// failed or cancelled (open). Refresh the result with GetAnnouncement instead
// of showing an error. "" when the answer names none.
func (e *APIError) AnnouncementStatus() string { return e.problemString("announcement_status") }

// Reason is why an ErrIntercomUnavailable refusal (422 intercom_unavailable)
// says intercom cannot run on the hub: "kid_hub" or "public_hub" (open). ""
// when the answer names none.
func (e *APIError) Reason() string { return e.problemString("reason") }

// UrgentScope says which pool an ErrUrgentBusy refusal (429
// intercom_urgent_busy) found full: "hub" or "platform" (open). "" when the
// answer names none.
func (e *APIError) UrgentScope() string { return e.problemString("scope") }

// SpeakerKind is the connection kind of a refused Receive (ErrNotASpeaker,
// 422 not_a_speaker): "home_assistant", "developer", "embedded"... "" when the
// answer names none.
func (e *APIError) SpeakerKind() string { return e.problemString("kind") }

// NotSpeakers lists the named connections that cannot play speech in a
// refused announcement (ErrNotASpeaker, 422 not_a_speaker); nil otherwise.
func (e *APIError) NotSpeakers() []string { return e.problemStrings("not_speakers") }

// Matched is how many speakers a refused announcement (ErrTooManyTargets, 422
// too_many_targets) resolved to. ok is false when the answer names no whole,
// non-negative count.
func (e *APIError) Matched() (matched int, ok bool) {
	value, isNumber := e.problemMember("matched").(float64)
	if !isNumber || value < 0 || value != math.Trunc(value) || value > maxJSONInteger {
		return 0, false
	}
	return int(value), true
}

// maxJSONInteger is the largest whole number every JSON decoder holds exactly.
const maxJSONInteger = 1<<53 - 1

// Known lists the ids a refused kind or connector list may use
// (ErrConnectorsInvalid, or a 422 connection_type_unknown); nil when the answer
// names none.
func (e *APIError) Known() []string { return e.problemStrings("known") }

// LinkClientID is the link that closes an ErrOwnerOnlyBesideLink refusal; ""
// when the answer names none.
func (e *APIError) LinkClientID() string { return e.problemString("link_client_id") }

// Links is how many links a hub carries, from an ErrHubScaleOutBreaksLinks
// refusal. ok is false when the answer names no whole, non-negative count.
func (e *APIError) Links() (links int, ok bool) {
	value, isNumber := e.problemMember("links").(float64)
	if !isNumber || value < 0 || value != math.Trunc(value) || value > maxJSONInteger {
		return 0, false
	}
	return int(value), true
}

// Settings names the settings an ErrPrivateHubOnly refusal is about; nil when
// the answer names none.
func (e *APIError) Settings() []string { return e.problemStrings("settings") }

// RefusedClientRefs lists the managed connections an access policy named
// (ErrManagedClient, 403 managed_client); nil otherwise.
func (e *APIError) RefusedClientRefs() []string { return e.problemStrings("refused_client_refs") }

// DeviceLoginPendingError is a device sign-in nobody has approved yet: poll
// again after Interval. A slow_down answer has already lengthened it, for good,
// on the DeviceAuthorization that was polled. It matches ErrDeviceLoginPending,
// and errors.As reaches the *APIError the API answered with (HTTP 400).
type DeviceLoginPendingError struct {
	// Interval is how long to wait before the next poll.
	Interval time.Duration
	// APIError is what the API answered.
	APIError *APIError
}

func (e *DeviceLoginPendingError) Error() string {
	return fmt.Sprintf("%v: nobody has approved the device sign-in yet; poll again in %s", ErrDeviceLoginPending, e.Interval)
}

// Unwrap makes a DeviceLoginPendingError match ErrDeviceLoginPending and ErrAPI.
func (e *DeviceLoginPendingError) Unwrap() []error {
	return []error{ErrDeviceLoginPending, apiErrorOrSentinel(e.APIError)}
}

// DeviceLoginDeniedError is a device sign-in the person refused in the
// browser. It matches ErrDeviceAccessDenied, and errors.As reaches the
// *APIError the API answered with.
type DeviceLoginDeniedError struct {
	APIError *APIError
}

func (e *DeviceLoginDeniedError) Error() string {
	return fmt.Sprintf("%v: the device sign-in request was denied in the browser", ErrDeviceAccessDenied)
}

// Unwrap makes a DeviceLoginDeniedError match ErrDeviceAccessDenied and ErrAPI.
func (e *DeviceLoginDeniedError) Unwrap() []error {
	return []error{ErrDeviceAccessDenied, apiErrorOrSentinel(e.APIError)}
}

// DeviceLoginExpiredError is a device sign-in code that expired before anyone
// approved it; start a new sign-in for a new code. It matches
// ErrDeviceCodeExpired, and errors.As reaches the *APIError the API answered
// with.
type DeviceLoginExpiredError struct {
	APIError *APIError
}

func (e *DeviceLoginExpiredError) Error() string {
	return fmt.Sprintf("%v: the device sign-in code expired before it was approved; start a new sign-in to get a new code", ErrDeviceCodeExpired)
}

// Unwrap makes a DeviceLoginExpiredError match ErrDeviceCodeExpired and ErrAPI.
func (e *DeviceLoginExpiredError) Unwrap() []error {
	return []error{ErrDeviceCodeExpired, apiErrorOrSentinel(e.APIError)}
}

// UnsupportedConnectionTypeError reports that the API could not make a
// connection of the kind asked for. Either it refused the kind (HTTP 422 about
// spec.connection_type; APIError carries the answer), or it made an ordinary
// connection instead, which the SDK then deleted (APIError is nil; ClientID
// and Deleted say what happened to it). It matches
// ErrUnsupportedConnectionType and ErrAPI.
type UnsupportedConnectionTypeError struct {
	// ConnectionType is the kind asked for.
	ConnectionType string
	// Answered is the kind the API made instead; "" when it named none.
	Answered string
	// ClientID is the connection the API made instead, when it made one.
	ClientID string
	// Deleted reports that the connection the API made instead is gone.
	Deleted bool
	// DeleteErr is why deleting it failed, when it did; remove it in the
	// dashboard.
	DeleteErr error
	// APIError is the API's refusal, when it refused.
	APIError *APIError
}

func (e *UnsupportedConnectionTypeError) Error() string {
	if e.APIError != nil {
		return fmt.Sprintf("%v: the Thalovant API cannot create a %q connection yet (HTTP %d: %s)",
			ErrUnsupportedConnectionType, e.ConnectionType, e.APIError.StatusCode, e.APIError.Detail)
	}
	answered := e.Answered
	if answered == "" {
		answered = "no type"
	}
	message := fmt.Sprintf("%v: the Thalovant API did not make a %q connection (it answered %q)",
		ErrUnsupportedConnectionType, e.ConnectionType, answered)
	if e.ClientID != "" && !e.Deleted {
		message += fmt.Sprintf("; deleting the connection it made instead (%s) failed, so remove it in the dashboard", e.ClientID)
	}
	return message
}

// Unwrap makes an UnsupportedConnectionTypeError match
// ErrUnsupportedConnectionType, and ErrAPI through the API's own answer when
// there is one.
func (e *UnsupportedConnectionTypeError) Unwrap() []error {
	return []error{ErrUnsupportedConnectionType, apiErrorOrSentinel(e.APIError)}
}

// ConnectionTypeUnavailableError reports that a link cannot be made on this
// hub (HTTP 422 connection_type_unavailable): a link, of either kind, is made
// only on the caller's own hub or one Thalovant runs. Nothing was made, so
// nothing is deleted. It is a kind of UnsupportedConnectionTypeError: it matches
// ErrConnectionTypeUnavailable, ErrUnsupportedConnectionType and ErrAPI, and
// errors.As reaches both the *UnsupportedConnectionTypeError and the *APIError
// the API answered with.
type ConnectionTypeUnavailableError struct {
	// Unsupported is the unsupported-kind error this is a kind of; its
	// APIError is the API's refusal.
	Unsupported *UnsupportedConnectionTypeError
}

// Reason is why (an open value, such as "hub_operated_by_another_account"); ""
// when the answer did not say.
func (e *ConnectionTypeUnavailableError) Reason() string {
	if e.Unsupported == nil || e.Unsupported.APIError == nil {
		return ""
	}
	return e.Unsupported.APIError.Reason()
}

func (e *ConnectionTypeUnavailableError) Error() string {
	reason := e.Reason()
	if reason == "" {
		reason = "no reason given"
	}
	return fmt.Sprintf("%v: a link cannot be made on this hub (%s); choose your own hub or one Thalovant runs", ErrConnectionTypeUnavailable, reason)
}

// Unwrap makes a ConnectionTypeUnavailableError match
// ErrConnectionTypeUnavailable and, through the unsupported-kind error,
// ErrUnsupportedConnectionType and ErrAPI.
func (e *ConnectionTypeUnavailableError) Unwrap() []error {
	if e.Unsupported == nil {
		return []error{ErrConnectionTypeUnavailable, ErrUnsupportedConnectionType}
	}
	return []error{ErrConnectionTypeUnavailable, e.Unsupported}
}

// CredentialsNotReplayedError reports that a connection create was answered
// from an earlier request with the same Idempotency-Key (the header
// Idempotent-Replayed: true, or a replay marker in the body). The connection
// exists, but its credentials were in the first answer only: the platform does
// not store them, so a replay carries none. The SDK does not hand back an
// identity it made up. Download the identity from the owner's own session, or
// delete the connection and create it again with a new key. It matches
// ErrCredentialsNotReplayed.
type CredentialsNotReplayedError struct {
	// Client is the replayed connection, without credentials.
	Client map[string]any
}

// ClientID is the connection's id; "" when the answer carried none.
func (e *CredentialsNotReplayedError) ClientID() string {
	id, _ := e.Client["id"].(string)
	return id
}

func (e *CredentialsNotReplayedError) Error() string {
	return fmt.Sprintf("%v: this create was answered from an earlier request with the same Idempotency-Key; "+
		"the connection exists, but its credentials were in the first answer only and are not stored. "+
		"Download its identity from the owner's session, or delete it and create it again with a new key", ErrCredentialsNotReplayed)
}

// Unwrap makes a CredentialsNotReplayedError match ErrCredentialsNotReplayed.
func (e *CredentialsNotReplayedError) Unwrap() error { return ErrCredentialsNotReplayed }

// AdmissionTimeoutError reports that a new connection was not admitted by its
// hub within the wait. It is a connection error and a timeout at once --
// errors.Is matches both ErrConnection and ErrTimeout, and Timeout reports
// true -- because the connection may still be admitted after it.
type AdmissionTimeoutError struct {
	// Wait is how long the wait lasted.
	Wait time.Duration
	// OperationID is the operation that was followed.
	OperationID string
}

func (e *AdmissionTimeoutError) Error() string {
	return fmt.Sprintf("%v: %v: the hub did not admit the connection within %s; it may still admit it later.", ErrConnection, ErrTimeout, e.Wait)
}

// Unwrap makes an AdmissionTimeoutError match ErrConnection and ErrTimeout.
func (e *AdmissionTimeoutError) Unwrap() []error { return []error{ErrConnection, ErrTimeout} }

// Timeout reports true, the way a net.Error that timed out does.
func (e *AdmissionTimeoutError) Timeout() bool { return true }

// AdmissionFailedError reports that the hub could not admit a new connection:
// the operation carrying it ended failed or timed_out on the platform, or the
// API refused the wait itself (for any reason but authentication, which
// WaitForAdmission returns as the *APIError it is). It matches ErrConnection;
// when the API refused the wait, errors.As also reaches its *APIError, with
// the status, code and detail it answered.
type AdmissionFailedError struct {
	// OperationID is the operation that was followed.
	OperationID string
	// Status is the operation's final status, when it reached one.
	Status OperationStatus
	// ErrorCode is the operation's own code, such as "gitops_push_rejected";
	// "" when it had none, and always "" when the API refused the wait (its
	// code is on the *APIError in Err).
	ErrorCode string
	// ErrorMessage is the operation's own explanation, when it gave one.
	ErrorMessage string
	// Err is the API's refusal of the wait, when that is what ended it.
	Err error
}

func (e *AdmissionFailedError) Error() string {
	detail := e.ErrorMessage
	if detail == "" {
		detail = e.ErrorCode
	}
	if detail == "" && e.Err != nil {
		detail = e.Err.Error()
	}
	if detail == "" {
		detail = "no detail"
	}
	if e.Status != "" {
		return fmt.Sprintf("%v: the hub could not admit the connection: operation %s ended %s: %s", ErrConnection, e.OperationID, e.Status, detail)
	}
	return fmt.Sprintf("%v: the hub could not admit the connection: %s", ErrConnection, detail)
}

// Unwrap makes an AdmissionFailedError match ErrConnection, and whatever the
// API answered when that is what ended the wait.
func (e *AdmissionFailedError) Unwrap() []error {
	if e.Err != nil {
		return []error{ErrConnection, e.Err}
	}
	return []error{ErrConnection}
}

// apiUnreachableError is a control-plane request that never got an answer. Its
// message is the one this SDK has always given; it matches ErrAPI as it always
// did, and ErrAPIUnreachable and ErrConnection besides.
type apiUnreachableError struct{}

func (apiUnreachableError) Error() string {
	return fmt.Sprintf("%v: control request failed", ErrAPI)
}

func (apiUnreachableError) Unwrap() []error {
	return []error{ErrAPI, ErrAPIUnreachable, ErrConnection}
}

// errNothingSent marks a send withdrawn before any of it was encrypted or
// written: the transport is still sound, so nothing is torn down for it.
var errNothingSent = errors.New("nothing was sent")

// errFinishing marks a send its caller stopped waiting for once its frame
// had begun to be written: the frame is written to the end in the
// background, since half of one would break the Noise stream, so nothing is
// torn down for it either. A write that then fails retires the session on its
// own.
var errFinishing = errors.New("the frame being written is finished without its caller")

// finishWithout runs write -- a frame already being written, which must run
// to the end -- and waits for it or for ctx, whichever comes first. done
// runs once write has returned, with its error, whatever the caller did.
func finishWithout(ctx context.Context, write func() error, done func(error)) error {
	result := make(chan error, 1)
	go func() {
		err := write()
		done(err)
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		select {
		case err := <-result:
			return err
		default:
		}
		return fmt.Errorf("%w: %w: %w", ErrTimeout, errFinishing, ctx.Err())
	}
}

// apiErrorOrSentinel is the API's answer when there is one, and ErrAPI when
// there is not, so a typed error always matches ErrAPI without ever
// unwrapping to a nil *APIError inside a non-nil interface.
func apiErrorOrSentinel(apiErr *APIError) error {
	if apiErr == nil {
		return ErrAPI
	}
	return apiErr
}

// problemFields reads the code and the sentence out of an API error body.
//
// Read from the body's own members first. When "detail" is itself an object,
// it is FastAPI's envelope around a structured refusal -- what the API sends
// when its Problem+JSON handler has not lifted that object's members to the
// top -- so the code and the sentence are read from inside it. Nothing is
// trimmed or shortened: the detail is the whole sentence.
func problemFields(problem map[string]any) (code string, detail string) {
	if problem == nil {
		return "", ""
	}
	// Indexing a nil map reads nothing, so a detail that is not an object
	// simply has no nested members.
	nested, _ := problem["detail"].(map[string]any)
	code = problemText(problem["code"])
	if code == "" {
		code = problemText(nested["code"])
	}
	// The sentence: the body's detail, else the detail inside an object detail,
	// else the body's message, else the message inside an object detail. The
	// intercom refusals (urgent_scope_required, intercom_urgent_busy, ...) carry
	// theirs in message; a detail sentence still wins.
	for _, sentence := range []any{problem["detail"], nested["detail"], problem["message"], nested["message"]} {
		if detail = problemText(sentence); detail != "" {
			break
		}
	}
	return code, detail
}

// problemFieldNames reads the names a refusal is about out of an API error
// body: the string entries of its "fields" list, even a list that names
// nothing (the API said none, so the answer is none); only when the body has
// no such list at the top, the string entries of the "fields" list inside a
// "detail" that is itself an object.
func problemFieldNames(problem map[string]any) []string {
	if problem == nil {
		return nil
	}
	nested, _ := problem["detail"].(map[string]any)
	for _, source := range []map[string]any{problem, nested} {
		list, isList := source["fields"].([]any)
		if !isList {
			continue
		}
		var names []string
		for _, entry := range list {
			if name, ok := entry.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}

// problemText is a string with something in it, exactly as sent; anything
// else -- a number, an object, a blank string -- is absent, which Go spells "".
func problemText(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	for _, r := range text {
		if !problemBlank(r) {
			return text
		}
	}
	return ""
}

// problemBlank is the whitespace the reference's str.strip() removes:
// unicode.IsSpace, plus the four information separators U+001C..U+001F that
// Python counts as whitespace and Go does not. A code made of those alone is
// no code in the reference, so it is none here either.
func problemBlank(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// ClientKeyRejectedError is a hub refusing this client's own Noise static key.
//
// A hub pins the first static key a connection presents and refuses any other
// for good, closing the link the moment the XX handshake that showed it ends.
// Two programs that read the same identity but keep their keys in different
// folders -- a satellite and a command-line tool run by another user, say --
// each present their own key, and whichever came second is locked out.
//
// KeyFolder is the folder this client's key is in; OtherKeyFolder, when there
// is a likely one, where another program reading the same identity keeps its
// key. The fix is to pair again (a new connection pins afresh), or to share
// the key folder: point every program that reads this identity at the folder
// holding the key the hub trusts (the transports' NoiseStateDir). It matches
// ErrClientKeyRejected, ErrHubRefused and ErrConnection.
type ClientKeyRejectedError struct {
	KeyFolder      string
	OtherKeyFolder string
}

func (e *ClientKeyRejectedError) Error() string {
	folder := e.KeyFolder
	if folder == "" {
		folder = "an unknown folder"
	}
	elsewhere := ""
	if e.OtherKeyFolder != "" {
		elsewhere = fmt.Sprintf(" Another program that reads the same identity may keep its key in %s, and the hub may have pinned that one.", e.OtherKeyFolder)
	}
	return fmt.Sprintf("%v: %v: it pinned a different key for this connection when it first connected. "+
		"This client's key is in %s.%s A new handshake cannot fix this. Re-pair, or share the key folder: "+
		"point every program that uses this identity at the folder holding the key the hub trusts (NoiseStateDir).",
		ErrConnection, ErrClientKeyRejected, folder, elsewhere)
}

// Unwrap makes a ClientKeyRejectedError match ErrClientKeyRejected, and through
// it ErrHubRefused, and ErrConnection.
func (e *ClientKeyRejectedError) Unwrap() []error {
	return []error{ErrClientKeyRejected, ErrConnection}
}
