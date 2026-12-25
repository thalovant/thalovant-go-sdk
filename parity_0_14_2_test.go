package thalovant

// Python 0.14.2's behaviour changes (its docs/0.14.2-porting.md, reference
// digest 1c4d9d53a07d), each against a real loopback HTTP peer where one is
// involved. The sentence falling back to "message" and "fields" are run by the
// shared api-error-vectors.json in api_error_vectors_test.go; the cases here
// cover what the vectors cannot: the intercom routes, the unreachable API, the
// native sign-in callback's port, and the redaction of user:password@.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const parityPerson = "Zoé Bérubé, le souper est prêt"

// echoingProblem is a 422 whose every validation entry repeats the request, as
// a regressed error handler might.
func echoingProblem(text string) map[string]any {
	return map[string]any{
		"status":  422,
		"code":    "validation_failed",
		"message": "Request validation failed",
		"input":   map[string]any{"text": text},
		"detail": []any{map[string]any{
			"type": "string_pattern_mismatch", "loc": []any{"body", "text"}, "msg": "String should match pattern",
			"input": text, "ctx": map[string]any{"pattern": "^[^<>]*$", "value": text},
		}},
		"errors": []any{map[string]any{
			"loc": []any{"body", "text"}, "msg": "bad", "input": map[string]any{"text": text}, "ctx": map[string]any{"echo": []any{text}},
		}},
	}
}

// everythingTheErrorShows is every form of the error a caller could print,
// log or encode, Problem included.
func everythingTheErrorShows(t *testing.T, apiErr *APIError) string {
	t.Helper()
	problem, err := json.Marshal(apiErr.Problem)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join([]string{
		apiErr.Error(), fmt.Sprintf("%v", apiErr), fmt.Sprintf("%+v", apiErr), fmt.Sprintf("%#v", apiErr),
		apiErr.Detail, apiErr.ProblemDetail, string(problem),
	}, "\n")
}

func asAPIError(t *testing.T, err error) *APIError {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *APIError, got %T %v", err, err)
	}
	return apiErr
}

func TestAnIntercomErrorKeepsNoInputAndNoCtxAtAnyDepth(t *testing.T) {
	api, fake := newIntercomAPI(t)
	fake.reply("POST", icBase+"/announce", icReply{Status: 422, Body: echoingProblem(parityPerson)})
	_, err := api.Announce(context.Background(), icHub, AnnounceOptions{Text: parityPerson, Targets: AllSpeakers()})
	apiErr := asAPIError(t, err)
	if shown := everythingTheErrorShows(t, apiErr); strings.Contains(shown, parityPerson) {
		t.Fatalf("the error shows what the person said: %s", shown)
	}
	if _, kept := apiErr.Problem["input"]; kept {
		t.Fatal("Problem kept a top-level input")
	}
	if strings.Contains(fmt.Sprint(apiErr.Problem), "ctx") {
		t.Fatalf("Problem kept a ctx: %v", apiErr.Problem)
	}
	wantDetail := []any{map[string]any{"type": "string_pattern_mismatch", "loc": []any{"body", "text"}, "msg": "String should match pattern"}}
	if !reflect.DeepEqual(apiErr.Problem["detail"], wantDetail) {
		t.Fatalf("detail = %v", apiErr.Problem["detail"])
	}
	wantErrors := []any{map[string]any{"loc": []any{"body", "text"}, "msg": "bad"}}
	if !reflect.DeepEqual(apiErr.Problem["errors"], wantErrors) {
		t.Fatalf("errors = %v", apiErr.Problem["errors"])
	}
	// The status, the code and the sentence are still there.
	if apiErr.StatusCode != 422 || apiErr.Code != "validation_failed" || apiErr.ProblemDetail != "Request validation failed" {
		t.Fatalf("lost the status, code or sentence: %+v", *apiErr)
	}
}

func TestAnIntercomErrorInsideADetailObjectKeepsNoInputEither(t *testing.T) {
	api, fake := newIntercomAPI(t)
	fake.reply("POST", icBase+"/announce", icReply{Status: 502, Body: map[string]any{"detail": map[string]any{
		"code": "hub_unreachable", "announcement_id": icAnn, "input": parityPerson, "ctx": map[string]any{"text": parityPerson},
	}}})
	_, err := api.Announce(context.Background(), icHub, AnnounceOptions{Text: parityPerson, Targets: AllSpeakers()})
	if !errors.Is(err, ErrHubUnreachable) {
		t.Fatalf("want ErrHubUnreachable, got %v", err)
	}
	apiErr := asAPIError(t, err)
	if apiErr.AnnouncementID() != icAnn {
		t.Fatalf("AnnouncementID = %q", apiErr.AnnouncementID())
	}
	if shown := everythingTheErrorShows(t, apiErr); strings.Contains(shown, parityPerson) {
		t.Fatalf("the error shows what the person said: %s", shown)
	}
	want := map[string]any{"detail": map[string]any{"code": "hub_unreachable", "announcement_id": icAnn}}
	if !reflect.DeepEqual(apiErr.Problem, want) {
		t.Fatalf("Problem = %v", apiErr.Problem)
	}
}

func TestEveryIntercomRouteDropsTheEcho(t *testing.T) {
	const room = "Chambre de Zoé Bérubé"
	speak := true
	calls := map[string]struct {
		method, path string
		run          func(api *ControlPlane) error
	}{
		"read settings": {"GET", icBase + "/settings", func(api *ControlPlane) error {
			_, err := api.GetIntercomSettings(context.Background(), icHub)
			return err
		}},
		"set settings": {"PUT", icBase + "/settings", func(api *ControlPlane) error {
			_, err := api.SetIntercomSettings(context.Background(), icHub, true)
			return err
		}},
		"speakers": {"GET", icBase + "/speakers", func(api *ControlPlane) error {
			_, err := api.ListIntercomSpeakers(context.Background(), icHub)
			return err
		}},
		"speaker": {"PATCH", icBase + "/speakers/c-1", func(api *ControlPlane) error {
			name := room
			_, err := api.UpdateIntercomSpeaker(context.Background(), icHub, "c-1", IntercomSpeakerUpdate{Room: &name, Receive: &speak})
			return err
		}},
		"get": {"GET", icBase + "/announcements/" + icAnn, func(api *ControlPlane) error {
			_, err := api.GetAnnouncement(context.Background(), icHub, icAnn)
			return err
		}},
		"cancel": {"POST", icBase + "/announcements/" + icAnn + "/cancel", func(api *ControlPlane) error {
			_, err := api.CancelAnnouncement(context.Background(), icHub, icAnn)
			return err
		}},
		"list": {"GET", icBase + "/announcements", func(api *ControlPlane) error {
			_, err := api.ListAnnouncements(context.Background(), icHub, AnnouncementListOptions{Limit: 5})
			return err
		}},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			api, fake := newIntercomAPI(t)
			fake.reply(call.method, call.path, icReply{Status: 422, Body: echoingProblem(room)})
			apiErr := asAPIError(t, call.run(api))
			if apiErr.StatusCode != 422 || apiErr.Code != "validation_failed" {
				t.Fatalf("status/code = %d %q (is the route %s %s?)", apiErr.StatusCode, apiErr.Code, call.method, call.path)
			}
			if shown := everythingTheErrorShows(t, apiErr); strings.Contains(shown, room) {
				t.Fatalf("the error shows the room: %s", shown)
			}
		})
	}
}

func TestAnErrorOnAnyOtherRouteKeepsTheWholeBody(t *testing.T) {
	const echoed = "synthetic-echo-outside-intercom"
	body := echoingProblem(echoed)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(422)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(server.Close)
	_, err := NewControlPlane(server.URL, "synthetic-token").GetHub(context.Background(), "hub-1")
	apiErr := asAPIError(t, err)
	// Problem is what the body said, unchanged ...
	want, _ := json.Marshal(body)
	got, _ := json.Marshal(apiErr.Problem)
	if string(got) != string(want) {
		t.Fatalf("Problem = %s, want the whole body %s", got, want)
	}
	// ... and the display line still never repeats it.
	if strings.Contains(apiErr.Error(), echoed) {
		t.Fatalf("Error() repeats the echo: %s", apiErr.Error())
	}
}

func TestIntercomRouteMatchesOnlyTheHubIntercomRoutes(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1/hubs/h-1/intercom":                       true,
		"/v1/hubs/h-1/intercom/announce":              true,
		"/v1/hubs/h-1/intercom/announcements?limit=5": true,
		"/v1/hubs/h-1/intercom?x=1":                   true,
		"/v1/hubs/h-1":                                false,
		"/v1/hubs/h-1/intercoms":                      false,
		"/v1/hubs/h-1/skills/intercom":                false,
		"/v1/hubs//intercom":                          false,
		"/v1/clients":                                 false,
	} {
		if got := intercomRoute.MatchString(path); got != want {
			t.Errorf("%s: matched %v, want %v", path, got, want)
		}
	}
}

func TestAnIntercomRateLimitStillSaysHowLongToWait(t *testing.T) {
	api, fake := newIntercomAPI(t)
	fake.reply("POST", icBase+"/announce", icReply{Status: 429, Body: map[string]any{"code": "rate_limited", "input": parityPerson}, Headers: map[string]string{"Retry-After": "12"}})
	_, err := api.Announce(context.Background(), icHub, AnnounceOptions{Text: parityPerson, Targets: AllSpeakers()})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
	apiErr := asAPIError(t, err)
	if apiErr.RetryAfter.Seconds() != 12 {
		t.Fatalf("RetryAfter = %v", apiErr.RetryAfter)
	}
	if shown := everythingTheErrorShows(t, apiErr); strings.Contains(shown, parityPerson) {
		t.Fatalf("the error shows what the person said: %s", shown)
	}
}

func TestAnUnreachableAPIKeepsNoTransportError(t *testing.T) {
	// A transport error can hold the request, and an announcement's text is in
	// its body.
	cause := errors.New("connect refused; request body " + parityPerson)
	control := NewControlPlane("https://api.example.invalid/", "synthetic-token")
	control.HTTPClient = &http.Client{Transport: failingControlRoundTripper{err: cause}}
	_, err := control.Announce(context.Background(), icHub, AnnounceOptions{Text: parityPerson, Targets: AllSpeakers()})
	if !errors.Is(err, ErrAPIUnreachable) || !errors.Is(err, ErrAPI) || !errors.Is(err, ErrConnection) {
		t.Fatalf("an API that never answered matches ErrAPIUnreachable, ErrAPI and ErrConnection: %v", err)
	}
	if errors.Is(err, cause) || strings.Contains(err.Error(), parityPerson) || strings.Contains(fmt.Sprintf("%+v %#v", err, err), parityPerson) {
		t.Fatalf("the transport error survived: %v", err)
	}
	// The whole chain is the three sentinels and nothing else.
	chain, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("%T does not unwrap to a list", err)
	}
	if got := chain.Unwrap(); !reflect.DeepEqual(got, []error{ErrAPI, ErrAPIUnreachable, ErrConnection}) {
		t.Fatalf("Unwrap() = %v", got)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Fatalf("an unreachable API has no status: %+v", *apiErr)
	}
}

func TestANativeSignInCallbackIsMatchedToItsRedirectURIByPort(t *testing.T) {
	begun := begin(t, NativeSignInOptions{ClientID: "app", RedirectURI: "http://127.0.0.1:41234/callback"})
	answer := func(target string) string { return target + "?code=abc&state=" + begun.State }
	if code, ok := begun.CodeFrom(answer("http://127.0.0.1:41234/callback")); !ok || code != "abc" {
		t.Fatalf("the callback that reached the port was refused: %q %v", code, ok)
	}
	for _, elsewhere := range []string{
		"http://127.0.0.1:41235/callback",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:port/callback",
		"http://127.0.0.1:41234/other",
		"https://127.0.0.1:41234/callback",
		"http://localhost:41234/callback",
	} {
		if _, ok := begun.CodeFrom(answer(elsewhere)); ok {
			t.Errorf("%s was taken for the callback of %s", elsewhere, begun.RedirectURI)
		}
	}
	// A default port written out or left out is the same port.
	secure := begin(t, NativeSignInOptions{ClientID: "app", RedirectURI: "https://app.example.invalid/callback"})
	secureAnswer := func(target string) string { return target + "?code=abc&state=" + secure.State }
	if _, ok := secure.CodeFrom(secureAnswer("https://app.example.invalid:443/callback")); !ok {
		t.Error("a written-out default port was refused")
	}
	if _, ok := secure.CodeFrom(secureAnswer("https://app.example.invalid:8443/callback")); ok {
		t.Error("another port was accepted")
	}
	if _, ok := secure.CodeFrom(secureAnswer("http://app.example.invalid:443/callback")); ok {
		t.Error("another scheme on that port was accepted")
	}
	// And the other way round: the redirect asked for the default port.
	written := begin(t, NativeSignInOptions{ClientID: "app", RedirectURI: "https://app.example.invalid:443/callback"})
	if _, ok := written.CodeFrom("https://app.example.invalid/callback?code=abc&state=" + written.State); !ok {
		t.Error("a redirect that wrote the default port was not matched by the same address without it")
	}
}

// redactionCases are written as the identity or a bootstrap result held them,
// and as they are shown without secrets: only user:password@ is cut, the host
// stays as written.
var redactionCases = [][2]string{
	{"https://zoe.berube:synthetic-pass@[::1]:8443/hive", "https://[::1]:8443/hive"},
	{"https://zoe.berube:synthetic-pass@example.invalid:bad", "https://example.invalid:bad"},
	{"https://zoe.berube:synthetic-pass@hub:99999", "https://hub:99999"},
	{"https://zoe.berube:synthetic-pass@:8443", "https://:8443"},
	{"https://zoe.berube:synthetic-pass@[::1/hive", "https://[::1/hive"},
	{"https://zoe.berube:synthetic-pass@hub.example.invalid", "https://hub.example.invalid"},
	{"wss://zoe.berube:synthetic-pass@hub.example.invalid/", "wss://hub.example.invalid/"},
	{"//zoe.berube:synthetic-pass@example.invalid/x", "//example.invalid/x"},
	// A scheme is read in any case, as net/url does.
	{"HTTPS://zoe.berube:synthetic-pass@hub.example.invalid/x", "HTTPS://hub.example.invalid/x"},
	{"Wss://zoe.berube:synthetic-pass@[::1]:8443", "Wss://[::1]:8443"},
	{"https://hub.example.invalid/x?y=1#z", "https://hub.example.invalid/x?y=1#z"},
	{"https://hub.example.invalid/x?mail=a@b#z", "https://hub.example.invalid/x?mail=a@b#z"},
	{"https://hub.example.invalid/", "https://hub.example.invalid/"},
	{"write to zoe@example.invalid", "write to zoe@example.invalid"},
	{"not a url@here", "not a url@here"},
	// The copy without tabs and newlines only locates the credentials: the
	// path's own newline and the scheme's tab stay as written.
	{"ht\ttps://zoe.berube:synthetic-pass@hub.example.invalid/a\nb", "ht\ttps://hub.example.invalid/a\nb"},
	{"https://zoe.berube:\tsynthetic-pass@hub.example.invalid/a\nb", "https://hub.example.invalid/a\nb"},
	// After "//" a backslash does not end the authority: a password can hold one.
	{`https://zoe.berube:synthetic\pass@hub.example.invalid/x`, "https://hub.example.invalid/x"},
	{`mqtt://zoe.berube:synthetic-pass\@hub.example.invalid/x`, "mqtt://hub.example.invalid/x"},
	{`mqtts://zoe.berube:synthetic-pass\@hub.example.invalid`, "mqtts://hub.example.invalid"},
	{"", ""},
	// The table of the Python SDK's docs/question-deadlines-porting.md.
	{"\x00https://user:pw@host", "\x00https://host"},
	{"\x00\fhttps:user:pw@host", "\x00\fhttps:host"},
	{"\x00//user:pw@host/x", "\x00//host/x"},
	{"ht\ttps://user:pw@\nhost/a", "ht\ttps://\nhost/a"},
	{"ht\ttps:/user:p\nw@\r\nhost/a\nb", "ht\ttps:/\r\nhost/a\nb"},
	{"https://\tuser:pw@host", "https://\thost"},
	{"HTTPS://user:pw@Host/x?#", "HTTPS://Host/x?#"},
	{"https:user:pw@host", "https:host"},
	{"ws:/user:pw@host", "ws:/host"},
	{"https:///user:pw@host", "https:///host"},
	{"https:\\\\user:pw@host/a@b", "https:\\\\host/a@b"},
	{"https://user:pw@[::1/hive", "https://[::1/hive"},
	{"mqtts://user:pw@host:8883/a@b", "mqtts://host:8883/a@b"},
	{"mqtt:\\\\user:pw@host", "mqtt:\\\\host"},
	{"mqtt:/alice@example.com", "mqtt:/alice@example.com"},
	{"mqtt:///topic@name", "mqtt:///topic@name"},
	{"mqtt:alice@example.com", "mqtt:alice@example.com"},
	{"https://host/a@b", "https://host/a@b"},
}

func TestRedactURLUserinfoCutsOnlyUserAndPasswordAndKeepsTheHostAsWritten(t *testing.T) {
	for _, tc := range redactionCases {
		if got := redactURLUserinfo(tc[0]); got != tc[1] {
			t.Errorf("redactURLUserinfo(%q) = %q, want %q", tc[0], got, tc[1])
		}
		if got := redactEndpointCredentials(tc[0]); got != tc[1] {
			t.Errorf("redactEndpointCredentials(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestBootstrapSummaryWithoutSecretsCutsUserinfoFromEveryURL(t *testing.T) {
	for _, tc := range redactionCases {
		written, shown := tc[0], tc[1]
		result := BootstrapIdentityResult{
			Identity: Identity{AccessKey: "ak", Password: "pw", SiteID: "site", DefaultMaster: written, DefaultPort: 443},
			Hub:      map[string]any{"id": "hub-1", "domain": written, "data_plane_endpoints": []any{map[string]any{"wss": written}}},
			Client:   map[string]any{"id": "c-1", "spec": map[string]any{"ref": written}},
			Endpoint: &SelectedHubEndpoint{Protocol: ProtocolWSS, Endpoint: written},
		}
		summary := result.Summary(false)
		if got := summary["identity"].(map[string]any)["default_master"]; got != shown {
			t.Errorf("default_master of %q = %q, want %q", written, got, shown)
		}
		if got := summary["selected_endpoint"]; got != shown {
			t.Errorf("selected_endpoint of %q = %q, want %q", written, got, shown)
		}
		if got := summary["hub"].(map[string]any)["domain"]; got != shown {
			t.Errorf("hub domain of %q = %v, want %q", written, got, shown)
		}
		nested := summary["hub"].(map[string]any)["data_plane_endpoints"].([]any)[0].(map[string]any)["wss"]
		if nested != shown {
			t.Errorf("a URL nested in the hub, from %q = %v, want %q", written, nested, shown)
		}
		if got := summary["client"].(map[string]any)["spec"].(map[string]any)["ref"]; got != shown {
			t.Errorf("client ref of %q = %v, want %q", written, got, shown)
		}
		if encoded, _ := json.Marshal(summary); strings.Contains(string(encoded), "synthetic-pass") {
			t.Errorf("%q: the summary still holds the password: %s", written, encoded)
		}
		// With secrets, every URL is as written.
		full := result.Summary(true)
		if got := full["identity"].(map[string]any)["default_master"]; got != written {
			t.Errorf("default_master with secrets = %q, want %q", got, written)
		}
		if got := full["selected_endpoint"]; got != written {
			t.Errorf("selected_endpoint with secrets = %q, want %q", got, written)
		}
	}
}

func TestIdentityEndpointsMapWithoutCredentialsKeepsTheHostAsWritten(t *testing.T) {
	endpoints := HubDataPlaneEndpoints{
		HTTPS: "https://zoe.berube:synthetic-pass@[::1]:8443/hive",
		WSS:   "wss://zoe.berube:synthetic-pass@:8443",
		MQTT:  "mqtts://hub.example.invalid:8883",
	}
	want := map[string]string{"https": "https://[::1]:8443/hive", "wss": "wss://:8443", "mqtt": "mqtts://hub.example.invalid:8883"}
	if got := endpoints.Map(true); !reflect.DeepEqual(got, want) {
		t.Fatalf("Map(true) = %v, want %v", got, want)
	}
	if got := endpoints.Map(false); got["https"] != endpoints.HTTPS || got["wss"] != endpoints.WSS {
		t.Fatalf("Map(false) must keep them as written: %v", got)
	}
}

// net/url.Parse reads userinfo only after "scheme://" or "//" (any case of
// scheme). Lenient parsers elsewhere (WHATWG, System.Uri) also read it after
// one slash, backslashes or leading whitespace, and the text still holds the
// password, so for display those spellings are cut too (as the Node and .NET
// SDKs do since CodeRabbit's findings on their ports).
func TestURLSpellingsWithUserinfoAreCutAndTheOthersAreNotURLsWithUserinfo(t *testing.T) {
	for _, written := range []string{
		"https:/zoe.berube:synthetic-pass@hub.example.invalid/x",
		"https:zoe.berube:synthetic-pass@hub.example.invalid",
		"WSS:zoe.berube:synthetic-pass@hub.example.invalid:8443/x?q=1",
		"https:\\\\zoe.berube:synthetic-pass@hub.example.invalid",
		" https://zoe.berube:synthetic-pass@hub.example.invalid",
		"ht\ttps://zoe.berube:synthetic-pass@hub.example.invalid",
		"https:/zoe.berube:synthetic-pass\n@hub.example.invalid",
		"\thttps://zoe.berube:synthetic-pass@hub.example.invalid",
	} {
		if got := redactURLUserinfo(written); strings.Contains(got, "synthetic-pass") || strings.Contains(got, "zoe.berube") {
			t.Errorf("redactURLUserinfo(%q) = %q", written, got)
		}
	}
	for _, written := range []string{"mqtt:zoe.berube@example.invalid", "https:hub.example.invalid/a@b", "zoe.berube@example.invalid"} {
		if got := redactURLUserinfo(written); got != written {
			t.Errorf("redactURLUserinfo(%q) = %q, want it unchanged", written, got)
		}
	}
	for _, written := range []string{"HTTPS://zoe.berube:synthetic-pass@hub.example.invalid", "hTtPs://zoe.berube:synthetic-pass@hub.example.invalid"} {
		parsed, err := url.Parse(written)
		if err != nil || parsed.User == nil {
			t.Fatalf("net/url should read userinfo in %q: %v", written, err)
		}
		if got := redactURLUserinfo(written); strings.Contains(got, "synthetic-pass") || strings.Contains(got, "zoe.berube") {
			t.Errorf("redactURLUserinfo(%q) = %q", written, got)
		}
	}
}

func TestAnIdentityPrintsNoUserinfoOfItsHubURL(t *testing.T) {
	identity := Identity{
		AccessKey: "ak", Password: "pw", SiteID: "site", DefaultPort: 443,
		DefaultMaster: "https://zoe.berube:synthetic-pass@hub.example.invalid",
	}
	for name, printed := range map[string]string{
		"String":   identity.String(),
		"GoString": identity.GoString(),
		"%v":       fmt.Sprintf("%v", identity),
		"%+v":      fmt.Sprintf("%+v", identity),
		"%#v":      fmt.Sprintf("%#v", identity),
		"%s":       fmt.Sprintf("%s", &identity),
		"%d":       fmt.Sprintf("%d", identity),
		"slog":     identity.LogValue().String(),
	} {
		if strings.Contains(printed, "synthetic-pass") || strings.Contains(printed, "zoe.berube") {
			t.Errorf("%s prints the hub URL's userinfo: %s", name, printed)
		}
		if !strings.Contains(printed, "https://hub.example.invalid") {
			t.Errorf("%s lost the host: %s", name, printed)
		}
	}
	// The identity file keeps the real value.
	if encoded, _ := json.Marshal(identity); !strings.Contains(string(encoded), "synthetic-pass") {
		t.Error("json.Marshal(Identity) is the identity-file form and must keep the URL as stored")
	}
	if identity.DefaultMaster != "https://zoe.berube:synthetic-pass@hub.example.invalid" {
		t.Error("printing changed the identity")
	}
}

// The default port is 5679 when an identity names none, and every spelling of it is read.
func TestDefaultPortIs5679AndEverySpellingIsRead(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{"key": "key", "password": "password", "site": "site", "host": "http://hub.local"}
	}
	none, err := IdentityFromMap(base())
	if err != nil || none.DefaultPort != 5679 {
		t.Fatalf("no port: %d, %v", none.DefaultPort, err)
	}
	for _, name := range []string{"default_port", "defaultPort", "port", "hub_http_port"} {
		values := base()
		values[name] = 5681
		got, err := IdentityFromMap(values)
		if err != nil || got.DefaultPort != 5681 {
			t.Fatalf("%s: %d, %v", name, got.DefaultPort, err)
		}
	}
}

// The port cases of the Python SDK's docs/question-deadlines-porting.md.
func TestABlankPortHidesNoOther(t *testing.T) {
	for _, tc := range []struct {
		fields map[string]any
		want   int // 0: the identity is refused
	}{
		{map[string]any{"defaultPort": "", "port": 5681}, 5681},
		{map[string]any{"default_port": "", "defaultPort": 5681}, 5681},
		{map[string]any{"defaultPort": nil, "port": 5681}, 5681},
		{map[string]any{"defaultPort": "  ", "port": 5681}, 5681},
		{map[string]any{"defaultPort": "  "}, 5679},
		{map[string]any{"defaultPort": "nope", "port": 5681}, 0},
	} {
		values := map[string]any{"key": "key", "password": "password", "site": "site", "host": "http://hub.local"}
		for name, value := range tc.fields {
			values[name] = value
		}
		got, err := IdentityFromMap(values)
		if tc.want == 0 {
			if !errors.Is(err, ErrIdentity) {
				t.Errorf("%v: %d, %v; want ErrIdentity", tc.fields, got.DefaultPort, err)
			}
		} else if err != nil || got.DefaultPort != tc.want {
			t.Errorf("%v: %d, %v; want %d", tc.fields, got.DefaultPort, err, tc.want)
		}
	}
}
