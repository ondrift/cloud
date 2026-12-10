package wallet

// billing.go — `drift wallet billing` and `drift wallet billing set`: the
// billing details the platform holds for the signed-in account, and the call
// that states them.
//
// The platform owns the details and every rule about them (which countries it
// accepts, what a VAT ID must look like); this file only asks the api's
// /ops/wallet/billing routes and prints the answer. Like every wallet verb,
// the account is the signed-in one: no flag here names an account, and the api
// would ignore one if it were sent.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// billingDetails is the platform's answer for GET /ops/wallet/billing: the
// newest version of the account's details.
type billingDetails struct {
	Version      int64     `json:"version"`
	Name         string    `json:"name"`
	AddressLines []string  `json:"address_lines"`
	PostalCode   string    `json:"postal_code"`
	City         string    `json:"city"`
	Country      string    `json:"country"`
	VATID        string    `json:"vat_id,omitempty"`
	InvoiceEmail string    `json:"invoice_email"`
	At           time.Time `json:"at"`
}

// billingSetRequest is what PUT /ops/wallet/billing carries. Every field is
// omitempty: a flag the customer did not give is not sent at all, never as an
// empty value. The platform stores each set as a new, complete version of the
// details and requires every field but the VAT ID, so a set that leaves a
// field out is refused.
type billingSetRequest struct {
	Name         string   `json:"name,omitempty"`
	AddressLines []string `json:"address_lines,omitempty"`
	PostalCode   string   `json:"postal_code,omitempty"`
	City         string   `json:"city,omitempty"`
	Country      string   `json:"country,omitempty"`
	VATID        string   `json:"vat_id,omitempty"`
	InvoiceEmail string   `json:"invoice_email,omitempty"`
}

// getBillingCmd returns `drift wallet billing`, with its `set` child.
func getBillingCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "billing",
		Short: "Print the billing details the platform holds for you",
		Long: "Prints the name, address, postal code, city, country, VAT ID and invoice\n" +
			"email the platform holds for the signed-in account. If none are set yet,\n" +
			"the platform's refusal says how to set them.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example: "  drift wallet billing\n" +
			"  drift wallet billing set --name \"Ada Lovelace\" --address \"1 Main St\" --postal-code \"1234 AB\" --city Amsterdam --country NL --vat-id NL123456789B01 --email ada@example.com",
		RunE: func(cmd *cobra.Command, _ []string) error {
			body, err := call("GET", "/ops/wallet/billing", nil, nil, "read your billing details")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var b billingDetails
			if err := json.Unmarshal(body, &b); err != nil {
				return fmt.Errorf("the platform returned billing details this version cannot read: %w", err)
			}
			printBilling(b)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	cmd.AddCommand(getBillingSetCmd())
	return cmd
}

func printBilling(b billingDetails) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\t"+dashIfEmpty(b.Name))
	fmt.Fprintln(w, "ADDRESS\t"+dashIfEmpty(strings.Join(b.AddressLines, ", ")))
	fmt.Fprintln(w, "POSTAL CODE\t"+dashIfEmpty(b.PostalCode))
	fmt.Fprintln(w, "CITY\t"+dashIfEmpty(b.City))
	fmt.Fprintln(w, "COUNTRY\t"+dashIfEmpty(b.Country))
	fmt.Fprintln(w, "VAT ID\t"+dashIfEmpty(b.VATID))
	fmt.Fprintln(w, "INVOICE EMAIL\t"+dashIfEmpty(b.InvoiceEmail))
	_ = w.Flush()
}

// getBillingSetCmd returns `drift wallet billing set`.
func getBillingSetCmd() *cobra.Command {
	var (
		name, postalCode, city, country, vatID, email string
		address                                       []string
		asJSON                                        bool
	)
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Set the billing details the platform holds for you",
		Long: "Sends the billing details to the platform, which stores them as a new\n" +
			"version of your details. Each set writes a complete new version, so name\n" +
			"every field but the VAT ID: a set that leaves a field out is refused.\n\n" +
			"Whether the details are in form (the country a two-letter code, the VAT ID\n" +
			"its country's shape) is the platform's to say; its refusal is printed in its\n" +
			"own words.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  drift wallet billing set --name \"Ada Lovelace\" --address \"1 Main St\" --postal-code \"1234 AB\" --city Amsterdam --country NL --vat-id NL123456789B01 --email ada@example.com",
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := json.Marshal(billingSetRequest{
				Name:         name,
				AddressLines: address,
				PostalCode:   postalCode,
				City:         city,
				Country:      country,
				VATID:        vatID,
				InvoiceEmail: email,
			})
			if err != nil {
				return err
			}
			body, err := call("PUT", "/ops/wallet/billing", nil, req, "set your billing details")
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Println(strings.TrimSpace(string(body)))
				return nil
			}
			var b billingDetails
			if err := json.Unmarshal(body, &b); err != nil {
				return fmt.Errorf("the platform returned billing details this version cannot read: %w", err)
			}
			fmt.Printf("Billing details saved (version %d).\n", b.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the name on the invoices")
	cmd.Flags().StringArrayVar(&address, "address", nil, "a line of the address; give the flag once per line")
	cmd.Flags().StringVar(&postalCode, "postal-code", "", "the postal code")
	cmd.Flags().StringVar(&city, "city", "", "the city")
	cmd.Flags().StringVar(&country, "country", "", "the country, as a two-letter code")
	cmd.Flags().StringVar(&vatID, "vat-id", "", "the VAT ID of an EU business, for reverse charge")
	cmd.Flags().StringVar(&email, "email", "", "the address the invoices are sent to")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the platform's reply verbatim")
	return cmd
}
