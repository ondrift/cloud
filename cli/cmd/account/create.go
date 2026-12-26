// create.go — `drift account create`. Two-step signup:
//
//  1. Initiate — POST /signup/initiate with {username, password,
//     email}. Password travels in plaintext over TLS; the auth
//     service bcrypts on receipt before persisting. The CLI does NOT bcrypt — that
//     keeps signup symmetric with login (which has always sent
//     plaintext) and lets the server enforce its own password
//     rules on the actual plaintext rather than on a hash.
//  2. Verify — user enters the 8-digit OTP from email, CLI POSTs
//     /signup/verify, server materialises the account and
//     returns the JWT pair.
//
// Password length and username shape are validated client-side as
// a UX nicety (so a typo doesn't round-trip the email-OTP step
// before failing). The server validates the same rules on receipt.
package account

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

var usernameRe = regexp.MustCompile(`^[a-z0-9]{2,32}$`)

// FirstRunHints is the block printed the instant signup succeeds: the literal
// first commands anyone is told to type, and for most people the first thing
// the product ever asks of them. Each line names its command in single quotes,
// and the column the `::` sits in is what keeps the block aligned.
//
// Exported because it is data, not decoration. A test in package main holds the
// whole command tree and resolves every command named here against it, which is
// the only way this text can be known to be typeable — a printed string is not
// a call, so nothing else notices when it names a command that does not exist.
var FirstRunHints = []string{
	"  1. Write a Driftfile                            :: 'drift file new'",
	"  2. See what it creates, and what it costs       :: 'drift plan'",
	"  3. Create the slice and deploy                  :: 'drift apply'",
	"\nManage slices                                    :: 'drift slice list'",
}

// usernameNote is said before a username is asked for: it is public, and it is
// kept for good.
const usernameNote = "Your username is part of the free address of each of your slices, where anyone can see it.\n" +
	"A deleted account's username cannot be registered again."

func GetCreateCmd() *cobra.Command {
	var username, password, email string
	var passwordStdin bool
	var inviteCode string

	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new account",
		Args:  cobra.NoArgs,
		// RunE, not Run. A `Run` handler has no error channel, so every refusal
		// below could only be printed and returned — and that exits 0. A signup
		// that failed reported success to the shell, so `drift account create …
		// && drift apply` went on to run against no session at all,
		// and `set -e` could not help because nothing failed as far as the shell
		// could see. `drift account login` had exactly this defect and was fixed;
		// the command beside it kept it.
		//
		// Returning is also what removes the doubled message: main() prints the
		// error once, to stderr, where an error belongs.
		RunE: func(cmd *cobra.Command, args []string) error {
			if username == "" {
				fmt.Println(common.Hint(usernameNote))
				username = common.PromptForInput("Username")
			}
			if email == "" {
				email = common.PromptForInput("Email")
			}

			// Password source — same precedence as `drift account
			// login`: --password-stdin > --password > interactive.
			// Repeat-prompt is skipped on the non-interactive paths
			// (the caller is asserting the value is what they meant).
			interactivePassword := false
			switch {
			case passwordStdin:
				password = common.ReadPasswordFromStdin()
			case password != "":
				fmt.Fprintln(os.Stderr,
					"warning: --password leaks the password to shell history and `ps`. "+
						"Prefer `--password-stdin` (echo $PASS | drift account create --password-stdin).")
			default:
				password = common.PromptForInputHidden("Password")
				interactivePassword = true
			}

			if interactivePassword {
				repeatPassword := common.PromptForInputHidden("Repeat password")
				if password != repeatPassword {
					return fmt.Errorf("those passwords don't match — try again")
				}
			}

			// Client-side validation, from common so signup and reset
			// cannot enforce two different rules. It is a UX nicety —
			// a typo should not round-trip the email-OTP step before
			// failing — and it is deliberately the SMALLER half: the
			// server also screens against a breach corpus this binary
			// does not carry, so a password can clear here and still
			// be refused on receipt, with a message saying why.
			if err := common.ValidatePassword(password); err != nil {
				return err
			}

			if !usernameRe.MatchString(username) {
				return fmt.Errorf("username must be 2-32 lowercase letters and numbers (no hyphens or special characters)")
			}

			// No account without reading and explicitly accepting the terms
			// first. There is no flag that skips this — unlike a cost prompt
			// or a destructive confirmation, there is no script that gets to
			// decide on a person's behalf that they accept.
			fmt.Printf("\nDrift's terms of service incorporate the acceptable-use policy by reference: %s\n", common.TermsURL)
			accepted := strings.ToLower(strings.TrimSpace(
				common.PromptForInput("Do you accept the terms of service and acceptable-use policy? [y/N]"),
			))
			if accepted != "y" && accepted != "yes" {
				return fmt.Errorf("account creation requires accepting the terms of service")
			}

			// Step 1: initiate signup — sends OTP to the user's email.
			// Password travels in plaintext over TLS; the auth service
			// bcrypts on receipt before persisting.
			fmt.Println("\nSending verification code...")

			initiatePayload, _ := json.Marshal(map[string]any{
				"username":       username,
				"password":       password,
				"email":          email,
				"invite_code":    inviteCode,
				"terms_accepted": true,
				"terms_version":  common.TermsVersion,
			})

			client := &http.Client{Timeout: 30 * time.Second}
			resp, err := client.Post(common.APIBaseURL+"/signup/initiate", "application/json", bytes.NewBuffer(initiatePayload))
			if err != nil {
				return common.TransportError("sign up", err)
			}
			body, err := common.CheckResponse(resp, "sign up")
			resp.Body.Close() // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
			if err != nil {
				return err
			}

			// Step 2: prompt for OTP and verify.
			// The code is always "000000" and the CLI skips the prompt
			// entirely either in local dev (DRIFT_ENV=local on the server)
			// or during a closed, invite-only alpha (the invite code already
			// gates access, so a second OTP round-trip is redundant) — the
			// server tells us which so the message shown is accurate.
			var initiateResp struct {
				OTPBypassed bool `json:"otp_bypassed"`
				InviteOnly  bool `json:"invite_only"`
			}
			_ = json.Unmarshal(body, &initiateResp)

			var code string
			if initiateResp.OTPBypassed {
				code = "000000"
				if initiateResp.InviteOnly {
					fmt.Println("Invite-only alpha — skipping email verification (your invite code is the gate).")
				} else {
					fmt.Println("Dev mode — skipping email verification.")
				}
			} else {
				fmt.Println("Check your email for an 8-digit verification code.")
				code = common.PromptForInput("Verification code")
			}

			verifyPayload, _ := json.Marshal(map[string]string{
				"username":  username,
				"code":      code,
				"device_id": common.GetOrCreateDeviceID(),
			})

			resp, err = client.Post(common.APIBaseURL+"/signup/verify", "application/json", bytes.NewBuffer(verifyPayload))
			if err != nil {
				return common.TransportError("verify your signup", err)
			}
			body, err = common.CheckResponse(resp, "verify your signup")
			resp.Body.Close() // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
			if err != nil {
				return err
			}

			// Parse tokens and save session.
			var tokenResp struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			}
			if err := json.Unmarshal(body, &tokenResp); err != nil || tokenResp.AccessToken == "" {
				return fmt.Errorf("Couldn't finish signing up: the API didn't return valid tokens. That's on us; please try again")
			}
			if err := common.SaveSession(tokenResp.AccessToken, tokenResp.RefreshToken); err != nil {
				return fmt.Errorf("signed up, but couldn't save your session to disk: %w", err)
			}

			fmt.Printf("\n\033[48;2;241;160;6m"+" "+"\033[0m"+" Welcome to Drift, %s!\n", username)
			fmt.Println("\n\033[48;2;61;213;166m" + " " + "\033[0m" + " Next steps:")
			for _, hint := range FirstRunHints {
				fmt.Println(hint)
			}
			fmt.Println("Happy building!")
			return nil
		},
		Example: `  drift account create
  drift account create --username alice --email alice@example.com
  drift account create -u alice -e alice@example.com -p s3cret`,
	}

	createCmd.Flags().StringVarP(&username, "username", "u", "", "Username (skips interactive prompt)")
	createCmd.Flags().StringVarP(&email, "email", "e", "", "Email address (skips interactive prompt)")
	createCmd.Flags().StringVarP(&password, "password", "p", "", "Password (DEPRECATED: leaks to ps + shell history; use --password-stdin)")
	createCmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Read the password from stdin (recommended for CI)")
	createCmd.Flags().StringVar(&inviteCode, "invite-code", "", "Invite code (required while the platform is in closed-alpha / invite-only mode)")
	createCmd.MarkFlagsMutuallyExclusive("password", "password-stdin")

	return createCmd
}
