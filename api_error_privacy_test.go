package thalovant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The words a person sent, as a 422 echoes them back: in a validation error's
// input, and in its ctx (a value_error's ctx.error repeats the value).
const (
	echoedWords   = "Zoé Bérubé a dit : allume la lumière du salon"
	echoedContext = "Bérubé refusé"
)

// echoingRefusal is a 422 as the API sends it for a route that echoes: the
// Problem+JSON errors list, and FastAPI's own detail list inside an object
// detail, each entry carrying input and ctx.
func echoingRefusal(t *testing.T) *APIError {
	t.Helper()
	body := `{"type":"about:blank","title":"RequestValidationError","status":422,` +
		`"detail":{"code":"validation_error","detail":[{"type":"value_error","loc":["body","text"],` +
		`"msg":"Value error","input":"` + echoedWords + `","ctx":{"error":"` + echoedContext + `"}}]},` +
		`"errors":[{"type":"string_too_long","loc":["body","name"],"msg":"String should have at most 120 characters",` +
		`"input":{"name":"` + echoedWords + `"},"ctx":{"max_length":120}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	_, err := NewControlPlane(server.URL, "synthetic-token").GetHub(context.Background(), "hub-1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("GetHub on a 422 returned %v, want an *APIError", err)
	}
	return apiErr
}

func TestAPIErrorNeverPrintsWhatTheBodyEchoed(t *testing.T) {
	apiErr := echoingRefusal(t)
	var err error = apiErr
	encoded, marshalErr := json.Marshal(apiErr)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	encodedValue, _ := json.Marshal(*apiErr)
	type outcome struct {
		Hub string
		Err *APIError
	}
	nested, _ := json.Marshal(outcome{Hub: "hub-1", Err: apiErr})
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("refused",
		"err", err, "value", *apiErr, "nested", outcome{Hub: "hub-1", Err: apiErr})
	printed := map[string]string{
		"json":        string(encoded),
		"json value":  string(encodedValue),
		"json nested": string(nested),
		"slog":        logged.String(),
		"%v":          fmt.Sprintf("%v", err),
		"%+v":         fmt.Sprintf("%+v", err),
		"%#v":         fmt.Sprintf("%#v", err),
		"%s":          fmt.Sprintf("%s", err),
		"%q":          fmt.Sprintf("%q", err),
		"%d":          fmt.Sprintf("%d", err),
		"%x":          fmt.Sprintf("%x", err),
		"value %v":    fmt.Sprintf("%v", *apiErr),
		"value %+v":   fmt.Sprintf("%+v", *apiErr),
		"value %s":    fmt.Sprintf("%s", *apiErr),
		"wrapped %d":  fmt.Sprintf("%d", &DeviceLoginDeniedError{APIError: apiErr}),
		"value %#v":   fmt.Sprintf("%#v", *apiErr),
		"value %d":    fmt.Sprintf("%d", *apiErr),
		"field %#v":   fmt.Sprintf("%#v", struct{ Err APIError }{*apiErr}),
		"field %d":    fmt.Sprintf("%d", struct{ Err APIError }{*apiErr}),
		"Sprint":      fmt.Sprint(err),
	}
	for form, text := range printed {
		for _, echoed := range []string{echoedWords, echoedContext} {
			if strings.Contains(text, echoed) {
				t.Errorf("%s printed what the body echoed (%q): %s", form, echoed, text)
			}
		}
	}
	for _, form := range []string{"json", "json value", "json nested"} {
		if !strings.Contains(printed[form], `"StatusCode":422`) || !strings.Contains(printed[form], echoOmitted) {
			t.Errorf("%s lost the status or the omission marker: %s", form, printed[form])
		}
	}
	if strings.Contains(printed["json"], `"ctx":{`) {
		t.Errorf("json kept a ctx: %s", printed["json"])
	}
	if printed["%v"] != apiErr.Error() || printed["%x"] != apiErr.Error() || printed["value %v"] != apiErr.Error() {
		t.Errorf("a verb printed something other than the display line: %q / %q / %q", printed["%v"], printed["%x"], printed["value %v"])
	}
	if printed["%#v"] != apiErr.GoString() {
		t.Errorf("%%#v = %q, want GoString %q", printed["%#v"], apiErr.GoString())
	}
}

func TestAPIErrorProblemStillHoldsTheWholeBody(t *testing.T) {
	apiErr := echoingRefusal(t)
	_, _ = json.Marshal(apiErr)
	entries, ok := apiErr.Problem["errors"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("Problem errors = %#v", apiErr.Problem["errors"])
	}
	entry := entries[0].(map[string]any)
	if entry["input"].(map[string]any)["name"] != echoedWords {
		t.Errorf("encoding the error changed Problem itself: %v", entry["input"])
	}
	if entry["ctx"].(map[string]any)["max_length"] != float64(120) {
		t.Errorf("Problem lost the ctx: %v", entry["ctx"])
	}
	if apiErr.Code != "validation_error" || apiErr.StatusCode != 422 {
		t.Errorf("code %q, status %d", apiErr.Code, apiErr.StatusCode)
	}
}

func TestAPIErrorWithoutAProblemEncodesAsBefore(t *testing.T) {
	encoded, err := json.Marshal(&APIError{StatusCode: 412, Detail: "ETag mismatch"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"StatusCode":412,"Detail":"ETag mismatch","Code":"","ProblemDetail":"","Problem":null,"Fields":null,"RetryAfter":0}`
	if string(encoded) != want {
		t.Errorf("json = %s, want %s", encoded, want)
	}
	for _, verb := range []string{"%v", "%#v", "%d", "%s"} {
		if printed := fmt.Sprintf(verb, (*APIError)(nil)); printed != "<nil>" {
			t.Errorf("%s of a nil *APIError = %q", verb, printed)
		}
	}
	if printed := (*APIError)(nil).GoString(); printed != "(*thalovant.APIError)(nil)" {
		t.Errorf("GoString of a nil *APIError = %q", printed)
	}
	if printed := fmt.Sprintf("%d", &DeviceLoginDeniedError{}); strings.Contains(printed, "PANIC") {
		t.Errorf("a wrapper around a nil *APIError: %q", printed)
	}
}

func TestWithoutEchoedInputsOmitsAnObjectDetailsOwnInput(t *testing.T) {
	problem := map[string]any{
		"detail": map[string]any{
			"type":  "value_error",
			"loc":   []any{"body", "name"},
			"input": "Zoé Bérubé",
			"ctx":   map[string]any{"error": "Zoé Bérubé is too long"},
		},
	}
	encoded, err := json.Marshal(APIError{StatusCode: 422, Problem: problem})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "Zoé") || !strings.Contains(string(encoded), echoOmitted) {
		t.Errorf("json kept the object detail's own input or ctx: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"value_error"`) {
		t.Errorf("json lost the detail's other members: %s", encoded)
	}
	detail := problem["detail"].(map[string]any)
	if detail["input"] != "Zoé Bérubé" || detail["ctx"].(map[string]any)["error"] == echoOmitted {
		t.Error("withoutEchoedInputs changed the caller's map")
	}
}

func TestWithoutEchoedInputsLeavesOtherShapesAlone(t *testing.T) {
	problem := map[string]any{
		"detail": "Request validation failed",
		"errors": []any{"not an object", map[string]any{"loc": []any{"body"}, "input": "Zoé"}},
		"input":  "a top-level member is not a validation entry",
	}
	clean := withoutEchoedInputs(problem)
	if clean["detail"] != "Request validation failed" || clean["input"] != problem["input"] {
		t.Errorf("changed members that are not validation entries: %v", clean)
	}
	entries := clean["errors"].([]any)
	if entries[0] != "not an object" || entries[1].(map[string]any)["input"] != echoOmitted {
		t.Errorf("entries = %v", entries)
	}
	if problem["errors"].([]any)[1].(map[string]any)["input"] != "Zoé" {
		t.Error("withoutEchoedInputs changed the caller's map")
	}
	if withoutEchoedInputs(nil) != nil {
		t.Error("a nil problem should stay nil")
	}
}

func TestGetProfileReturnsTheSignedInAccount(t *testing.T) {
	var path, auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"00000000-0000-4000-8000-000000000001","email":"zoe.berube@example.test","display_name":"Zoé Bérubé","role":"user","plan":"free"}}`))
	}))
	defer server.Close()
	profile, err := NewControlPlane(server.URL, "synthetic-token").GetProfile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/users/profile" || auth != "Bearer synthetic-token" {
		t.Errorf("asked %s with %q", path, auth)
	}
	if profile["display_name"] != "Zoé Bérubé" || profile["plan"] != "free" {
		t.Errorf("profile = %v", profile)
	}
}

func TestGetProfileWithoutADataObjectReturnsTheAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"u-1","display_name":"Zoé Bérubé"}`))
	}))
	defer server.Close()
	profile, err := NewControlPlane(server.URL, "synthetic-token").GetProfile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if profile["id"] != "u-1" {
		t.Errorf("profile = %v", profile)
	}
}

func TestGetProfileRefusedIsAnAuthError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":401,"detail":"Could not validate credentials"}`))
	}))
	defer server.Close()
	_, err := NewControlPlane(server.URL, "synthetic-token").GetProfile(context.Background())
	if !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}
