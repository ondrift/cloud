// Package wallet is `drift wallet`: the euro balance on your account, what has
// moved through it, your invoices, and a top-up.
//
// The platform's payments service owns the ledger, the invoices and every
// decision about money (the smallest top-up, what is credited, and when). These
// commands only ask the api's /ops/wallet routes and print the answer; the CLI
// holds no copy of a minimum, a price or a tax rule. The account is the signed-in
// one: no command here names an account, and the api would ignore one if it were
// sent.
package wallet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
)

// GetCmd returns the `drift wallet` group.
func GetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "wallet",
		Short: "Your euro balance and its invoices: see them, add to it",
		Long: "Your account holds a balance in euros. It is money you have paid in and not\n" +
			"yet spent; nothing is ever taken from it except for a price shown to you\n" +
			"first. Every confirmed top-up earns an invoice, and these commands print\n" +
			"what the platform sent.",
		Example: "  drift wallet balance\n" +
			"  drift wallet history\n" +
			"  drift wallet invoices\n" +
			"  drift wallet invoice DR000042\n" +
			"  drift wallet topup 10\n" +
			"  drift wallet billing\n" +
			"  drift wallet billing set --country NL --email ada@example.com",
		GroupID: "account",
	}
	cmd.AddCommand(getBalanceCmd(), getHistoryCmd(), getInvoicesCmd(), getInvoiceCmd(), getTopUpCmd(), getBillingCmd())
	return cmd
}

type balanceReply struct {
	Account      string `json:"account"`
	BalanceCents int64  `json:"balance_cents"`
	// Exempt is true when the platform never refuses this account's debits for
	// want of balance: BalanceCents is not a figure to show as real money.
	Exempt bool `json:"exempt,omitempty"`
}

func getBalanceCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:          "balance",
		Short:        "Print your balance in euros",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  drift wallet balance",
		RunE: func(cmd *cobra.Command, _ []string) error {
			body, err := call("GET", "/ops/wallet/balance", nil, nil, "read your balance")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var b balanceReply
			if err := json.Unmarshal(body, &b); err != nil {
				return fmt.Errorf("the platform returned a balance this version cannot read: %w", err)
			}
			if b.Exempt {
				fmt.Println("exempt")
				return nil
			}
			fmt.Println(formatEuros(b.BalanceCents))
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}

// historyEntry is one line of the ledger. AmountCents is signed: money in is
// positive, money out is negative.
type historyEntry struct {
	Seq          int64     `json:"seq"`
	Kind         string    `json:"kind"`
	AmountCents  int64     `json:"amount_cents"`
	BalanceCents int64     `json:"balance_cents"`
	Ref          string    `json:"ref"`
	At           time.Time `json:"at"`
}

// defaultHistoryLimit is the page this command asks for, so it knows when a
// page was full and there may be more.
const defaultHistoryLimit = 20

func getHistoryCmd() *cobra.Command {
	var (
		limit  int
		before int64
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:          "history",
		Short:        "List what moved your balance, newest first",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example: "  drift wallet history\n" +
			"  drift wallet history --limit 100\n" +
			"  drift wallet history --before 41",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 200 {
				return fmt.Errorf("--limit must be between 1 and 200")
			}
			if before < 0 {
				return fmt.Errorf("--before must be an entry number from a previous page")
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if before > 0 {
				q.Set("before", strconv.FormatInt(before, 10))
			}
			body, err := call("GET", "/ops/wallet/history", q, nil, "read your wallet history")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var page struct {
				Entries []historyEntry `json:"entries"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return fmt.Errorf("the platform returned a history this version cannot read: %w", err)
			}
			if len(page.Entries) == 0 {
				if before > 0 {
					fmt.Println("No older entries.")
				} else {
					fmt.Println("Nothing has moved your balance yet.")
				}
				return nil
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "WHEN\tWHAT\tAMOUNT\tBALANCE\tFOR")
			for _, e := range page.Entries {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
					e.At.Local().Format("2006-01-02 15:04:05"),
					kindLabel(e.Kind),
					formatSigned(e.AmountCents),
					formatEuros(e.BalanceCents),
					dashIfEmpty(e.Ref),
				)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if len(page.Entries) >= limit {
				oldest := page.Entries[len(page.Entries)-1].Seq
				fmt.Printf("\n%s\n", common.Hint(fmt.Sprintf("older: drift wallet history --before %d", oldest)))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", defaultHistoryLimit, "entries per page (1 to 200)")
	cmd.Flags().Int64Var(&before, "before", 0, "only entries older than this entry number, from a previous page")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}

// invoiceParty is one side of an invoice, as the platform sent it. The seller
// carries the company and VAT numbers, the buyer the VAT ID and the invoice
// email; the fields the platform left out are left out here too.
type invoiceParty struct {
	Name                      string   `json:"name"`
	AddressLines              []string `json:"address_lines,omitempty"`
	PostalCode                string   `json:"postal_code,omitempty"`
	City                      string   `json:"city,omitempty"`
	Country                   string   `json:"country,omitempty"`
	CompanyRegistrationNumber string   `json:"company_registration_number,omitempty"`
	VATNumber                 string   `json:"vat_number,omitempty"`
	VATID                     string   `json:"vat_id,omitempty"`
	InvoiceEmail              string   `json:"invoice_email,omitempty"`
}

// invoiceDoc is one invoice or credit note exactly as the platform sent it.
// GrossCents is signed: negative on a credit note. VATRateBP is basis points,
// printed as sent, never turned into a percentage here.
type invoiceDoc struct {
	Number      string       `json:"number"`
	Account     string       `json:"account"`
	Seller      invoiceParty `json:"seller"`
	Buyer       invoiceParty `json:"buyer"`
	Date        time.Time    `json:"date"`
	Description string       `json:"description"`
	GrossCents  int64        `json:"gross_cents"`
	NetCents    int64        `json:"net_cents"`
	VATRateBP   int64        `json:"vat_rate_bp"`
	VATCents    int64        `json:"vat_cents"`
	Treatment   string       `json:"treatment"`
	RefersTo    string       `json:"refers_to,omitempty"`
	Mock        bool         `json:"mock,omitempty"`
	MockNotice  string       `json:"mock_notice,omitempty"`
}

func getInvoicesCmd() *cobra.Command {
	var (
		limit  int
		before string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:          "invoices",
		Short:        "List your invoices, newest first",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example: "  drift wallet invoices\n" +
			"  drift wallet invoices --limit 100\n" +
			"  drift wallet invoices --before 2026-11-02T10:00:00Z",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 200 {
				return fmt.Errorf("--limit must be between 1 and 200")
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if before != "" {
				if _, err := time.Parse(time.RFC3339Nano, before); err != nil {
					return fmt.Errorf("--before must be a date and time from a previous page, like 2026-11-02T10:00:00Z")
				}
				q.Set("before", before)
			}
			body, err := call("GET", "/ops/wallet/invoices", q, nil, "read your invoices")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var page struct {
				Invoices []invoiceDoc `json:"invoices"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return fmt.Errorf("the platform returned an invoice list this version cannot read: %w", err)
			}
			if len(page.Invoices) == 0 {
				if before != "" {
					fmt.Println("No older invoices.")
				} else {
					fmt.Println("No invoices yet.")
				}
				return nil
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "WHEN\tNUMBER\tWHAT\tAMOUNT")
			for _, inv := range page.Invoices {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
					inv.Date.Local().Format("2006-01-02 15:04:05"),
					inv.Number,
					dashIfEmpty(inv.Description),
					formatSigned(inv.GrossCents),
				)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if len(page.Invoices) >= limit {
				oldest := page.Invoices[len(page.Invoices)-1].Date
				fmt.Printf("\n%s\n", common.Hint(fmt.Sprintf("older: drift wallet invoices --before %s", oldest.UTC().Format(time.RFC3339Nano))))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", defaultHistoryLimit, "invoices per page (1 to 200)")
	cmd.Flags().StringVar(&before, "before", "", "only invoices older than this date and time, from a previous page")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}

func getInvoiceCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:          "invoice <number>",
		Short:        "Print one invoice, every line the platform sent",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Example:      "  drift wallet invoice DR000042",
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := call("GET", "/ops/wallet/invoices/"+url.PathEscape(args[0]), nil, nil, "read your invoice")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var inv invoiceDoc
			if err := json.Unmarshal(body, &inv); err != nil {
				return fmt.Errorf("the platform returned an invoice this version cannot read: %w", err)
			}
			return printInvoice(inv)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}

// printInvoice prints one invoice with every line the platform returned. The
// figures are the platform's: money prints through money.go, the VAT rate as
// the basis points it came as, and nothing is computed here.
func printInvoice(inv invoiceDoc) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	row := func(label, value string) { fmt.Fprintf(w, "%s\t%s\n", label, value) }
	row("NUMBER", inv.Number)
	row("DATE", inv.Date.Local().Format("2006-01-02 15:04:05"))
	row("WHAT", dashIfEmpty(inv.Description))
	row("TREATMENT", dashIfEmpty(inv.Treatment))
	if inv.RefersTo != "" {
		row("CORRECTS", inv.RefersTo)
	}
	row("GROSS", formatEuros(inv.GrossCents))
	row("NET", formatEuros(inv.NetCents))
	row("VAT RATE (BP)", strconv.FormatInt(inv.VATRateBP, 10))
	row("VAT", formatEuros(inv.VATCents))
	// One side of the invoice: the name, each address line, then each field
	// the platform sent, one per line. Fields it left out are not printed.
	party := func(label string, p invoiceParty, fields ...string) {
		row(label, p.Name)
		for _, line := range p.AddressLines {
			fmt.Fprintf(w, "\t%s\n", line)
		}
		for i := 0; i+1 < len(fields); i += 2 {
			if fields[i+1] != "" {
				row(label+" "+fields[i], fields[i+1])
			}
		}
	}
	party("SELLER", inv.Seller,
		"POSTAL CODE", inv.Seller.PostalCode, "CITY", inv.Seller.City, "COUNTRY", inv.Seller.Country,
		"COMPANY NO", inv.Seller.CompanyRegistrationNumber, "VAT NO", inv.Seller.VATNumber)
	party("BUYER", inv.Buyer,
		"POSTAL CODE", inv.Buyer.PostalCode, "CITY", inv.Buyer.City, "COUNTRY", inv.Buyer.Country,
		"VAT ID", inv.Buyer.VATID, "INVOICE EMAIL", inv.Buyer.InvoiceEmail)
	if inv.MockNotice != "" {
		row("NOTE", inv.MockNotice)
	}
	return w.Flush()
}

type topUpReply struct {
	PaymentID string `json:"payment_id"`
	Status    string `json:"status"`
	PayURL    string `json:"pay_url"`
	// VATCents, VATRateBP and Treatment are the breakdown of the amount from
	// the platform's own VAT table. A reply from a platform that does not
	// send them carries none, and Treatment is empty then.
	VATCents  int64  `json:"vat_cents"`
	VATRateBP int64  `json:"vat_rate_bp"`
	Treatment string `json:"treatment"`
}

func getTopUpCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "topup <euros>",
		Short: "Add euros to your balance",
		Long: "Starts a top-up of the amount you give, in euros, and prints where to pay.\n" +
			"A reply that carries a VAT breakdown prints it before where to pay; a reply\n" +
			"without one prints none. The balance moves when the payment is confirmed,\n" +
			"not when you run this.\n\n" +
			"The smallest top-up is the platform's to say; if the amount is too small the\n" +
			"refusal tells you what it is.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Example: "  drift wallet topup 10\n" +
			"  drift wallet topup 12.50",
		RunE: func(cmd *cobra.Command, args []string) error {
			cents, err := parseEuros(args[0])
			if err != nil {
				return err
			}
			req, err := json.Marshal(map[string]int64{"amount_cents": cents})
			if err != nil {
				return err
			}
			body, err := call("POST", "/ops/wallet/topup", nil, req, "start a top-up")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var t topUpReply
			if err := json.Unmarshal(body, &t); err != nil {
				return fmt.Errorf("the platform returned a top-up this version cannot read: %w", err)
			}
			printTopUp(cents, t)
			if t.Status == "paid" {
				// The payment is already confirmed, so the balance read now
				// includes it. A failed read here changes nothing about the
				// top-up and is not reported as one.
				if b, err := call("GET", "/ops/wallet/balance", nil, nil, "read your balance"); err == nil {
					var br balanceReply
					if json.Unmarshal(b, &br) == nil {
						fmt.Printf("Your balance is %s.\n", formatEuros(br.BalanceCents))
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}

// printTopUp says what a started top-up is, by the status the platform gave,
// then the VAT breakdown the platform returned, then where to pay. Only
// "paid" says the money arrived.
func printTopUp(cents int64, t topUpReply) {
	amount := formatEuros(cents)
	switch t.Status {
	case "paid":
		fmt.Printf("Topped up %s (payment %s).\n", amount, t.PaymentID)
	case "pending":
		fmt.Printf("Started a top-up of %s (payment %s). Your balance moves when it is paid.\n", amount, t.PaymentID)
	default:
		fmt.Printf("The top-up of %s (payment %s) is %s. Nothing was added to your balance.\n", amount, t.PaymentID, dashIfEmpty(t.Status))
	}
	printVATBreakdown(t)
	if t.Status == "pending" && t.PayURL != "" {
		fmt.Printf("Pay at: %s\n", t.PayURL)
	}
}

// printVATBreakdown prints the VAT breakdown the platform returned with a
// top-up: the amount, the rate and the treatment, all the platform's own
// figures. A reply that carries none, from a platform that does not send them
// yet, prints nothing.
func printVATBreakdown(t topUpReply) {
	if t.Treatment == "" {
		return
	}
	fmt.Printf("VAT: %s at %s (%s).\n", formatEuros(t.VATCents), formatRateBP(t.VATRateBP), t.Treatment)
}

// formatRateBP prints a rate the platform sent in basis points as a percent:
// 2100 is "21%" and 2550 is "25.5%". Integer arithmetic only, so no float
// touches a rate and nothing is rounded.
func formatRateBP(bp int64) string {
	whole, frac := bp/100, bp%100
	if frac == 0 {
		return fmt.Sprintf("%d%%", whole)
	}
	return fmt.Sprintf("%d.%s%%", whole, strings.TrimRight(fmt.Sprintf("%02d", frac), "0"))
}

// call makes one request to the api and returns the body of a 2xx.
func call(method, path string, query url.Values, payload []byte, op string) ([]byte, error) {
	target := common.APIBaseURL + path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	var (
		resp *http.Response
		err  error
	)
	if payload != nil {
		resp, err = common.DoJSONRequest(method, target, bytes.NewReader(payload))
	} else {
		resp, err = common.DoRequest(method, target, nil)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return common.CheckResponse(resp, op)
}

// kindLabel names a ledger entry kind the way a person says it. A kind this
// version does not know is printed as the platform sent it.
func kindLabel(kind string) string {
	switch kind {
	case "topup":
		return "top-up"
	case "grant":
		return "credit granted"
	case "booking":
		return "slice period"
	case "renewal":
		return "renewal"
	case "resize":
		return "resize"
	case "refund":
		return "refund"
	}
	return dashIfEmpty(kind)
}

// formatSigned prints a movement with an explicit sign: money in is +€10.00,
// money out is -€2.40.
func formatSigned(cents int64) string {
	if cents >= 0 {
		return "+" + formatEuros(cents)
	}
	return formatEuros(cents)
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
