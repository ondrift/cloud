package common

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

// NotLoggedInHints is what DRIFT-1011 tells a caller with no session to type.
//
// `drift account create`, NOT `signup`. The account group registers create,
// login, logout, whoami, list, use, mfa, token, member, export,
// reset-password, audit and delete — there has never been a `signup`. So the one user who most needs
// working advice, on the first failure a new install hits, was sent to
// `unknown command "signup" for "drift account"`.
//
// DECLARED HERE RATHER THAN INLINED so cmd/drift's TestPrintedHintsNameRealCommands
// can resolve every command it names against the real tree. That check already
// existed and could not see this text, because a string printed from inside a
// closure is not a call — which is exactly how a suggestion naming nothing
// survived in the CLI's most-reached error.
var NotLoggedInHints = []string{
	"you're not logged in. Run `drift account login` (or `drift account create` if you don't have an account yet).",
	"  Scripting this? Mint a token with `drift account token create` and put it in " + TokenEnv + ".",
}

// SessionExpiredMessage is what a person sees when the platform rejected the
// refresh of an access token that aged out (DRIFT-1001). It is declared here so
// cmd/drift's TestPrintedHintsNameRealCommands can resolve the command it names.
const SessionExpiredMessage = "session expired — run 'drift account login' to re-authenticate"

func NewAuthenticatedRequest(method, url string, body io.Reader) (*http.Request, error) {
	return newAuthenticatedRequestCtx(context.Background(), method, url, body)
}

func newAuthenticatedRequestCtx(ctx context.Context, method, url string, body io.Reader) (*http.Request, error) {
	var token string

	// A PERSONAL ACCESS TOKEN REPLACES THE SESSION ENTIRELY, and is checked
	// first. A CI job has no session file, and a developer's machine that has
	// one must not quietly use it in preference to the credential the caller
	// explicitly handed this invocation — that would make DRIFT_TOKEN a hint
	// rather than an instruction, and the command would run with the owner's
	// scopes while appearing to run with the token's.
	if raw := PersonalAccessToken(); raw != "" {
		exchangedToken, err := patAccessToken(ctx, raw)
		if err != nil {
			return nil, err
		}
		token = exchangedToken
	} else {
		sessionToken, _, err := GetTokenFromSession()
		if err != nil {
			// The first failure a new install hits, and it used to surface as the
			// raw filesystem error — an absolute path to a session file the user has
			// never heard of, for the condition "you have not logged in yet".
			return nil, Failf("DRIFT-1011", "%s", strings.Join(NotLoggedInHints, "\n"))
		}
		token = sessionToken
	}

	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	// The Driftfile format this binary implements, on every authenticated
	// request rather than only on the ones that carry a manifest.
	//
	// Here because this is the one place every authenticated request passes
	// through, and because the value is a property of the BINARY, not of the
	// call — deciding per-endpoint which requests deserve it is how a client
	// ends up declaring itself on some paths and not others.
	req.Header.Set(DriftfileFormatHeader, ImplementedDriftfileFormat)

	if slice := GetActiveSlice(); slice != "" {
		req.Header.Set("X-Slice", slice)
	}

	return req, nil
}

// DoRequest executes an authenticated HTTP request. If the server returns 401
// (token expired), it automatically refreshes the JWT using the stored refresh
// token and retries once. The body parameter is read, buffered, and replayed
// on retry so callers don't need to worry about re-seekable readers.
func DoRequest(method, url string, body io.Reader) (*http.Response, error) {
	return DoRequestWithContentType(method, url, "", body)
}

// DoRequestWithContext is like DoRequest but binds the request (and its
// post-refresh retry) to ctx. Use it for best-effort calls that must not
// stall a command on the default 30s client timeout — pass a context with a
// short deadline and treat a deadline error as "skip the optimization".
func DoRequestWithContext(ctx context.Context, method, url string, body io.Reader) (*http.Response, error) {
	return doRequestWithHeaders(ctx, method, url, body, nil)
}

// DoJSONRequest is a convenience wrapper for JSON request bodies.
func DoJSONRequest(method, url string, body io.Reader) (*http.Response, error) {
	return DoRequestWithContentType(method, url, "application/json", body)
}

// DoRequestWithContentType is like DoRequest but sets the Content-Type header
// on both the original request and the post-refresh retry. Pass an empty
// contentType to skip setting it.
func DoRequestWithContentType(method, url, contentType string, body io.Reader) (*http.Response, error) {
	headers := map[string]string{}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	return DoRequestWithHeaders(method, url, body, headers)
}

// DoRequestWithHeaders is like DoRequest but applies the given headers to
// both the original request and the post-refresh retry.
func DoRequestWithHeaders(method, url string, body io.Reader, headers map[string]string) (*http.Response, error) {
	return doRequestWithHeaders(context.Background(), method, url, body, headers)
}

// DoRequestWithin is DoRequestWithHeaders for a request that takes longer than
// the 30 seconds every other one is allowed, such as an upload: each send is
// given within.
func DoRequestWithin(within time.Duration, method, url string, body io.Reader, headers map[string]string) (*http.Response, error) {
	client := &http.Client{Timeout: within, Transport: httpClient.Transport}
	return doRequest(context.Background(), client, method, url, body, headers)
}

// doRequestWithHeaders is the context-aware core shared by all request
// helpers. ctx bounds both the initial send and the post-refresh retry.
func doRequestWithHeaders(ctx context.Context, method, url string, body io.Reader, headers map[string]string) (*http.Response, error) {
	return doRequest(ctx, httpClient, method, url, body, headers)
}

// doRequest sends through client.
func doRequest(ctx context.Context, client *http.Client, method, url string, body io.Reader, headers map[string]string) (*http.Response, error) {
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = io.ReadAll(body)
		if err != nil {
			return nil, fmt.Errorf("failed to read request body: %w", err)
		}
	}

	sendOnce := func() (*http.Response, error) {
		req, err := newAuthenticatedRequestCtx(ctx, method, url, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return client.Do(req)
	}
	// A slice cooled for want of requests answers its first call with a 503 that
	// says it is warming. That is a wait, not a failure: see warming.go.
	//
	// Every reply that reaches the caller, the retry after a refresh included, is
	// compared with the route contract this binary speaks. The comparison reads a
	// header and changes nothing about the response: see routecontract.go.
	send := func() (*http.Response, error) {
		resp, err := waitWhileWarming(ctx, sendOnce)
		if err == nil {
			noteRouteContract(resp)
		}
		return resp, err
	}

	// First contact with the platform in this invocation also refreshes this
	// machine's copy of the Driftfile format. It rides along here rather than
	// living in `project deploy` because the format should be current whenever
	// the CLI has spoken to the platform AT ALL — a user who logs in today and
	// deploys on a plane tomorrow should be deploying against today's format,
	// not the one from whenever they last ran a project command.
	//
	// Bounded to once per process, best-effort, and never able to fail the
	// caller's actual request.
	RefreshDriftfileSchema()

	resp, err := send()
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	// NOT EVERY 401 IS AN EXPIRED SESSION. Some are the platform answering the
	// request it was asked: this action needs a fresh proof of identity, or this
	// snapshot needs its passphrase. Both are 401 and both are the caller's to
	// act on, so refreshing the token and re-sending answers a question nobody
	// asked — and re-sends whatever single-use credential the request carried.
	//
	// That is not theoretical. A snapshot download spends a step-up grant on the
	// attempt that carries it; the platform then refuses for a wrong passphrase,
	// this retried with the SPENT grant, and the user was told their proof of
	// identity had "already been used" instead of that their passphrase was
	// wrong. The real refusal never reached them.
	if isApplicationRefusal(resp) {
		return resp, nil
	}
	resp.Body.Close() // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.

	// A PAT caller has no refresh token and needs none: it holds the credential
	// itself, so the fix for an access token that aged out mid-command is to
	// present it again. Routing this through RefreshAccessToken would look for a
	// session file that does not exist and tell a pipeline to run
	// `drift account login`, which is advice for a person at a terminal.
	if raw := PersonalAccessToken(); raw != "" {
		forgetExchangedToken()
		return send()
	}

	// Attempt token refresh. A 401 here is ambiguous on its own — it can mean
	// the access token simply aged out (refresh fixes it, invisibly) or that
	// the platform is unavailable and cannot say. Only the refresh's OWN
	// failure mode tells them apart, so it decides the message.
	if err := RefreshAccessToken(); err != nil {
		if errors.Is(err, ErrPlatformUnavailable) {
			return nil, Failf("DRIFT-1012", "%s", MaintenanceMessage)
		}
		if errors.Is(err, ErrSessionRevoked) {
			return nil, Failf("DRIFT-1018", "%s", SessionRevokedMessage)
		}
		return nil, Failf("DRIFT-1001", "%s", SessionExpiredMessage)
	}

	return send()
}

// isApplicationRefusal reports whether a 401 is the platform answering the
// request rather than rejecting the session, and RESTORES the body either way
// so the caller still reads it whole.
//
// Recognised by a machine-readable key, never by the sentence: the prose in
// `error` is free to change, and a client matching on it breaks the first time
// somebody improves the wording. A key the platform grows later and this does
// not know reads as a session problem, which is the behaviour that was there
// before — wrong, but no more wrong than it already was.
func isApplicationRefusal(resp *http.Response) bool {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	// Put back what was consumed, before deciding anything. The caller reads
	// this body on every path out of here, including the ones that conclude
	// this was an ordinary expired session.
	rest := resp.Body
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(body), rest), Closer: rest}
	if err != nil {
		return false
	}

	var refusal struct {
		StepUp     string `json:"step_up_required"`
		Passphrase string `json:"passphrase_required"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	return refusal.StepUp != "" || refusal.Passphrase != ""
}

// readCloser rejoins a reader that has been peeked at with the closer that owns
// the underlying connection. Closing the original is what returns it to the
// pool, so the Closer must stay the response's own.
type readCloser struct {
	io.Reader
	io.Closer
}

// isSessionRevoked reports whether a refresh refusal is the platform's theft
// response rather than an ordinary expiry.
//
// Recognised by the two sentences auth/routes/refresh.go answers with, pinned by
// TestARevokedSessionSaysWhyAndWhatToDo. The platform sends no machine-readable
// key for these, so the wording is the contract until it does; an unrecognised
// refusal reads as the ordinary expiry, which is what it was before.
func isSessionRevoked(detail string) bool {
	return strings.Contains(detail, "device mismatch") || strings.Contains(detail, "reuse detected")
}

// RefreshAccessToken uses the stored refresh token to obtain a new access
// token from the API, persisting both new tokens to the session file.
// Exported so callers can proactively refresh a locally-expired access token
// (e.g. the portal's pre-launch session gate) without waiting for a 401.
func RefreshAccessToken() error {
	_, refreshToken, err := GetTokenFromSession()
	if err != nil {
		return err
	}
	if refreshToken == "" {
		return fmt.Errorf("no refresh token stored")
	}

	body, _ := json.Marshal(map[string]string{
		"refresh_token": refreshToken,
		"device_id":     GetOrCreateDeviceID(),
	})

	resp, err := httpClient.Post(APIBaseURL+"/refresh", "application/json", bytes.NewReader(body))
	if err != nil {
		// Never reached the platform at all — that is unavailability, not a
		// verdict on the token.
		return fmt.Errorf("%w: %w", ErrPlatformUnavailable, err)
	}
	defer resp.Body.Close()

	// A refresh can fail two ways that look identical to the caller and are
	// opposite in meaning. REJECTED (401/403) means the refresh token is no
	// longer good and the user really must log in again. UNAVAILABLE (5xx)
	// means the platform could not answer — the token may be perfectly valid
	// and nobody knows yet.
	//
	// Collapsing them is what produced the worst message this CLI has shipped:
	// during a store outage every command said "run 'drift account login' to
	// re-authenticate", and following that advice logged the user out of a
	// platform that could not log them back in.
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		// The platform says WHY in the body, and three different reasons used to
		// print one sentence. A device mismatch or a replayed token is its theft
		// response, with its own next step.
		refusal, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		if isSessionRevoked(extractDetail(refusal)) {
			return fmt.Errorf("%w (refresh returned %d)", ErrSessionRevoked, resp.StatusCode)
		}
		return fmt.Errorf("%w (refresh returned %d)", ErrSessionRejected, resp.StatusCode)
	case resp.StatusCode >= 500:
		return fmt.Errorf("%w (refresh returned %d)", ErrPlatformUnavailable, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("refresh returned %d", resp.StatusCode)
	}

	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("failed to parse refresh response: %w", err)
	}

	return SaveSession(result.AccessToken, result.RefreshToken)
}
