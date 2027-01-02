# Suggestions

## Stop `HubSession.Run` on the other two TLS refusals

- **Problem:** HTTPS polling (`requireTLSEndpoint`, `transport.go`) and MQTT (`transport_mqtt.go`) refuse an endpoint without TLS with a plain `ErrConnection`, so `HubSession.Run` dials it again without end. The `ws://` refusal has `ErrCleartextRefused` and ends `Run` at once.
- **Proposal:** return a kind of `ErrCleartextRefused` there too, once the other SDKs agree on the rule. These two have no `AllowCleartext`, so their message must not offer it.
- **Impact:** low effort per SDK; a wrong endpoint is reported once instead of retried in silence.

## A typed page for `ListClients`

- **Problem:** `ListClients` returns `map[string]any`, because the Python reference returns the raw body and names none of its fields. Callers pick the list and the next cursor out by hand.
- **Proposal:** once the reference (or the API contract) names the fields, add a `ClientList` struct with JSON tags beside the raw call, as `AnnouncementList` did for announcements.
- **Impact:** low effort; blocked on the reference, not on this SDK.

## `ai_disclosure`, notifications and fleet devices

- **Problem:** the API sends `ai_disclosure` on sign-in token answers (contract 14) and has `/v1/notifications` and `/v1/fleet/devices`. No SDK covers them, the reference included (2026-12-14 audit).
- **Proposal:** port them after the Python reference adds them with vectors. `ai_disclosure` comes first.
- **Impact:** medium for apps that must show the disclosure.

## NFC-normalise the announcement text

- **Problem:** the API counts the 280 characters after NFC; this SDK counts as sent (no normaliser in the standard library, `golang.org/x/text` is not a dependency), so a decomposed text can be refused locally that the API accepts.
- **Proposal:** either add `golang.org/x/text/unicode/norm` (one more module in the supply chain, already an indirect neighbour of `golang.org/x/net`) or drop the local count and let the API's 422 decide.
- **Impact:** low effort; closes the one place the Go rule is stricter than the reference.

## Shared intercom vectors

- **Problem:** `intercom` has no conformance vectors; the text rule (NFC, 1-280, `<` `>`, control/bidi/format characters, lone surrogates), the do-not-disturb rule (valid IANA zone, `start != end`) and the problem-code to error-kind mapping are proved by each SDK's own tests and can drift between five implementations on different Unicode and timezone databases (the Go port already differs on NFC).
- **Proposal:** an `intercom-vectors.json` in the Python reference (text, target, DND and error-kind cases), claimed by the capability.
- **Impact:** low effort; one more file for every consumer.

## A typed result for the sign-ins

- **Problem:** `BrowserLogin`, `InteractiveLogin` and `LoginWithBrowser` answer the raw token map
  (`map[string]any`), as the porting brief asks for this round, so a caller re-reads
  `access_token`, `scopes`, `expires_at` and `ai_disclosure` by hand. `PollDeviceLogin` already
  answers an `*APIToken`.
- **Proposal:** once the reference adds `ai_disclosure` to its token type, add
  `BrowserLoginToken`-style typed variants (or an `APIToken.AIDisclosure`) beside the map ones,
  without changing the existing signatures.
- **Impact:** low effort; fewer field-name mistakes in CLIs.

## Retire the older reference digest after the Python merge

- **Problem:** `contracts/sdk-parity.json` accepts both `57c7e71f6456…` and `6dfb3bb31ac7…` during
  the browser-login rollout.
- **Proposal:** once thalovant-python-sdk#113 is on `main`, drop the older digest in a small
  follow-up and re-run the parity check.
- **Impact:** trivial; keeps the acceptance record honest about what it reviewed.

## Document browser sign-in on docs.thalovant.com

- **Problem:** the README's "Signing in through the browser" section is the only prose for
  `InteractiveLogin` and `BrowserLogin`; the Go page on docs.thalovant.com still describes device
  login as the way to sign in without a password.
- **Proposal:** add the chooser, the browser rule, the options and the errors to the Go SDK page in
  the same release train (AGENTS.md asks for it).
- **Impact:** low effort; owner or docs-repository step.

## Bound control-plane response bodies

- **Problem:** `ControlPlane.send` reads JSON responses without a size cap (`control.go`, `sendWithin` with limit 0). Only `GetBridgeAvatar` passes a cap (4 MiB). A misconfigured endpoint or proxy could stream far more into memory on the other routes.
- **Proposal:** give `send` a generous default cap (for example 16 MiB) through `sendWithin`, and refuse a larger body with an `*APIError`, as the avatar read does.
- **Impact:** low effort; removes a memory-exhaustion path for every control-plane call.

## Typed models for the other control-plane reads

- **Problem:** most control-plane methods (`GetHub`, `ListHubs`, `ListHubSkills`, ...) answer `map[string]any`, so every caller re-reads the same fields (see `HubDisplayName` in `hubs.go`). Chat apps and `GetOperation` answer typed values.
- **Proposal:** add typed variants next to the map ones (`GetHubResource`, ...) using `controlInto` from `chat_apps.go`, without changing the existing signatures.
- **Impact:** medium effort; fewer field-name mistakes in apps, and compile-time checks when the API adds members.

## Fields on hand-built APIError values

- **Problem:** `APIError.refusal()` reads `Code` from `Problem` when a caller built the error by hand, but `Fields` is only filled by `apiErrorFromResponse`.
- **Proposal:** if hand-built errors matter to callers, add an accessor that falls back to `problemFieldNames(e.Problem)`.
- **Impact:** small; only affects code that constructs `APIError` literals (mostly tests).

## Shared vectors for `usual_form`

- **Problem:** `UsualForm` (`language_matching.go`) drifted from the Python reference's `usual_form` on empty subtags and macrolanguage members, and the Rust port still answers the old way. `language-matching-vectors.json` covers `closest_lang` only, so the parity gate could not see either difference; it took running both implementations on the same tags.
- **Proposal:** record `usual_form` over a fixed tag list in the reference (the shared data's language, alias, macrolanguage and likely-subtag keys, the matching vectors' tags, and malformed ones; 4,453 tags here) as a new shared vector file, and have every port assert it, the way `TestUsualForm` pins a handful of cases now.
- **Impact:** medium. Which language a listing is retried in decides what a hub appears to offer; one shared file would catch this class of drift in every port at once.

## Hub-side deduplication of questions by request id

- **Problem:** a question cut after its first byte cannot be resent safely, because the hub would run a second copy (a light switched twice, two timers).
- **Proposal:** the hub remembers the `request_id` of each utterance it dispatched for a minute and drops a repeat, and says so in its HELLO; only then may the SDKs resend a written question.
- **Impact:** medium effort, hub and all SDKs; closes the remaining case.

**Managed hub recovery.** Keep the late-answer and cancellation checks when changing request deadlines.

## End an `Ask` at once when the hub refuses the link

- **Problem:** `Client.AskWithOptions()` on a first-contact link the hub refuses writes the question, the hub closes, and the ask runs to its timeout (12 s by default) and returns `ErrTimeout`. The refusal is known within a second: `WSSTransport` now keeps it per connection (`hubLink` in `hub_link.go`).
- **Proposal:** let the ask's collector also wait on the link its question went out on, and return the link's refusal (`*ClientKeyRejectedError`, `ErrHubRefused`) or `ErrConnection` when it ends before any answer. Same for `Query`.
- **Impact:** small; an error 11 seconds sooner and with the real reason. Needs care with the question's wait for a link that comes back (`question.go`).

## Let `HubSession.Connect` use the per-connection verdict

- **Problem:** `HubSession.settle()` (`session.go`) decides "still up after the window" with its own timer, looking at `Alive(client)` from another goroutine. `Client` now has the answer from the goroutine that reads the socket.
- **Proposal:** when the session's client is a `*Client` over a transport that keeps a verdict, wait on that verdict; keep the timer for other clients and for `WithSettle` values other than the default.
- **Impact:** small; one rule instead of two, and no window that ends before the reader has run.
