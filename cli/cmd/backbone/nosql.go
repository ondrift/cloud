package backbone

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

func nosqlCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "nosql",
		Short: "Read and write JSON documents to the Backbone NoSQL store",
		Example: "  drift backbone nosql write --data '{\"_id\":\"user-1\",\"name\":\"Alice\"}'\n" +
			"  drift backbone nosql list --field _id --value user-1\n" +
			"  drift backbone nosql read --key 1_1764900000000000000\n" +
			"  drift backbone nosql list --collection users --field status --value active\n" +
			"  drift backbone nosql drop old-logs",
	}
	cmd.AddCommand(nosqlWriteCmd(), nosqlReadCmd(), nosqlListCmd(), nosqlDropCmd())
	return cmd
}

func nosqlWriteCmd() *cobra.Command {
	var collection, data string
	cmd := &cobra.Command{
		Use:   "write",
		Short: "Write a JSON document to a collection",
		Long: "Write a JSON document to a collection.\n\n" +
			"The slice gives every document its own key, `_key`, which `list` shows and\n" +
			"`read --key` takes. A field the document carries, `key` included, is stored as\n" +
			"data and never used as its key.\n\n" +
			"Give the document an `_id` to write it again rather than add a second one: a write\n" +
			"whose `_id` matches a document in the collection replaces that document.",
		Example: "  drift backbone nosql write --data '{\"_id\":\"user-1\",\"name\":\"Alice\"}'\n" +
			"  drift backbone nosql write --collection users --data '{\"_id\":\"user-2\",\"name\":\"Bob\"}'",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if data == "" {
				e := fmt.Errorf("Couldn't write document: --data is required.")
				return e
			}

			var body map[string]any
			if err := json.Unmarshal([]byte(data), &body); err != nil {
				e := fmt.Errorf("Couldn't write document: that doesn't look like valid JSON — %v", err)
				return e
			}
			if collection != "" {
				body["collection"] = collection
			}

			payload, _ := json.Marshal(body)
			resp, err := common.DoJSONRequest(
				http.MethodPost,
				common.APIBaseURL+"/ops/backbone/write",
				bytes.NewBuffer(payload),
			)
			if err != nil {
				e := common.TransportError("write document", err)
				return e
			}
			defer resp.Body.Close()

			if _, err := common.CheckResponse(resp, "write document"); err != nil {
				return err
			}

			if collection != "" {
				fmt.Printf("Document written to collection %q\n", collection)
			} else {
				fmt.Println("Document written")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&collection, "collection", "", "Collection name (default: \"default\")")
	cmd.Flags().StringVar(&data, "data", "", "JSON document to write")
	_ = cmd.MarkFlagRequired("data")
	return cmd
}

func nosqlDropCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "drop <collection>",
		Short:   "Delete a NoSQL collection and all its documents",
		Example: "  drift backbone nosql drop old-logs\n  drift backbone nosql drop temp-data",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			url := fmt.Sprintf("%s/ops/backbone/nosql/drop?collection=%s", common.APIBaseURL, url.QueryEscape(name))
			resp, err := common.DoJSONRequest(http.MethodPost, url, nil)
			if err != nil {
				e := common.TransportError("drop collection", err)
				return e
			}
			defer resp.Body.Close()

			if _, err := common.CheckResponse(resp, "drop collection"); err != nil {
				return err
			}
			fmt.Printf("Collection %q dropped\n", name)
			return nil
		},
	}
}

// nosqlPageMax is the largest page the platform will return, whatever --limit asks
// for. It is also the page size --all walks with, since a smaller one only buys
// round trips.
const nosqlPageMax = 1000

// fetchNoSQLPage reads one page, resuming after a document key when given one.
func fetchNoSQLPage(collection, field, value, after string, limit int) ([]json.RawMessage, error) {
	reqURL := fmt.Sprintf("%s/ops/backbone/nosql/list?collection=%s&limit=%d", common.APIBaseURL, url.QueryEscape(collection), limit)
	if field != "" && value != "" {
		reqURL += "&field=" + url.QueryEscape(field) + "&value=" + url.QueryEscape(value)
	}
	if after != "" {
		reqURL += "&after=" + url.QueryEscape(after)
	}

	resp, err := common.DoRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, common.TransportError("list documents", err)
	}
	defer resp.Body.Close()

	b, err := common.CheckResponse(resp, "list documents")
	if err != nil {
		return nil, err
	}
	var docs []json.RawMessage
	if err := json.Unmarshal(b, &docs); err != nil {
		return nil, fmt.Errorf("couldn't read the list response: %w", err)
	}
	return docs, nil
}

// readNoSQLPages reads a collection a page at a time, in key order, resuming
// after a document key when given one, until it runs out of documents or has read
// maxDocs of them (0 reads them all). more says the collection holds documents
// beyond maxDocs: it is found by asking for one more document, which is not
// returned, so a collection of exactly maxDocs is not taken for a larger one.
func readNoSQLPages(collection, field, value, after string, maxDocs int) (docs []json.RawMessage, more bool, err error) {
	cursor := after
	for {
		page := nosqlPageMax
		if maxDocs > 0 {
			page = min(page, maxDocs-len(docs))
		}
		got, err := fetchNoSQLPage(collection, field, value, cursor, page)
		if err != nil {
			return nil, false, err
		}
		docs = append(docs, got...)
		if len(got) < page {
			return docs, false, nil
		}
		next := storageKeyOf(got[len(got)-1])
		if next == "" {
			return nil, false, fmt.Errorf("couldn't page %q: a document came back with no _key", collection)
		}
		// A full page that does not move the cursor would loop forever. Say so
		// rather than printing a short list as if it were the whole collection.
		if next == cursor {
			return nil, false, fmt.Errorf("couldn't page %q: the collection did not advance past _key %s", collection, cursor)
		}
		cursor = next
		if maxDocs > 0 && len(docs) >= maxDocs {
			beyond, err := fetchNoSQLPage(collection, field, value, cursor, 1)
			if err != nil {
				return nil, false, err
			}
			return docs, len(beyond) > 0, nil
		}
	}
}

// ReadNoSQLCollection reads up to maxDocs documents of a collection, in key order,
// as many pages of at most 1000 as that takes, and says whether the collection
// holds more. It is a read: nothing is written.
func ReadNoSQLCollection(collection string, maxDocs int) (docs []json.RawMessage, more bool, err error) {
	return readNoSQLPages(collection, "", "", "", maxDocs)
}

// storageKeyOf reads the `_key` a page's last document carries — the position the
// next page resumes from.
func storageKeyOf(doc json.RawMessage) string {
	var d struct {
		Key string `json:"_key"`
	}
	if json.Unmarshal(doc, &d) != nil {
		return ""
	}
	return d.Key
}

func nosqlListCmd() *cobra.Command {
	var collection, field, value, after string
	var limit int
	var all bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List documents in a collection, with optional field filtering",
		Long: `List documents in a collection.

One request returns at most 1000 documents, so a bigger collection needs paging.
Use --all to read the whole thing, or --after to resume from a document's _key.
Without either, a full page prints the command that continues it — rows come back
in key order rather than newest-first, so what a capped read omits is arbitrary
rather than merely the oldest.`,
		Example: "  drift backbone nosql list\n  drift backbone nosql list --collection users\n  drift backbone nosql list --collection users --field status --value active\n  drift backbone nosql list --collection orders --limit 10\n  drift backbone nosql list --collection ops --all\n  drift backbone nosql list --collection ops --after 996_1786513835945132303",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			page := limit
			var docs []json.RawMessage
			if all {
				var err error
				if docs, _, err = readNoSQLPages(collection, field, value, after, 0); err != nil {
					return err
				}
			} else {
				var err error
				if docs, err = fetchNoSQLPage(collection, field, value, after, page); err != nil {
					return err
				}
			}

			if len(docs) == 0 {
				fmt.Println("(no documents)")
				return nil
			}

			for _, doc := range docs {
				var pretty bytes.Buffer
				json.Indent(&pretty, doc, "", "  ") // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
				fmt.Println(pretty.String())
			}
			fmt.Printf("\n%d document(s)\n", len(docs))

			// A page that came back exactly full is indistinguishable from a complete
			// collection, which is the whole trap. Name the command that continues it.
			if !all && len(docs) == page {
				if k := storageKeyOf(docs[len(docs)-1]); k != "" {
					fmt.Printf("\nThere may be more. Continue with --after %s, or read the whole collection with --all\n", k)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&collection, "collection", "default", "Collection name")
	cmd.Flags().StringVar(&field, "field", "", "Filter by field name")
	cmd.Flags().StringVar(&value, "value", "", "Filter by field value (requires --field)")
	cmd.Flags().IntVar(&limit, "limit", 100, "Maximum number of documents to return (the platform caps one request at 1000)")
	cmd.Flags().StringVar(&after, "after", "", "Resume after this document's _key")
	cmd.Flags().BoolVar(&all, "all", false, "Read the whole collection, paging until it is exhausted")
	return cmd
}

func nosqlReadCmd() *cobra.Command {
	var collection, key string
	cmd := &cobra.Command{
		Use:   "read",
		Short: "Read a document by key from a collection",
		Example: "  drift backbone nosql read --key 1_1764900000000000000\n" +
			"  drift backbone nosql read --collection users --key 2_1764900000000000000",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if key == "" {
				e := fmt.Errorf("Couldn't read document: --key is required.\nHint: to browse every document in a collection instead, use 'drift backbone nosql list --collection <name>'.")
				return e
			}

			reqURL := fmt.Sprintf("%s/ops/backbone/read?key=%s", common.APIBaseURL, url.QueryEscape(key))
			if collection != "" {
				reqURL += "&collection=" + url.QueryEscape(collection)
			}

			resp, err := common.DoRequest(http.MethodGet, reqURL, nil)
			if err != nil {
				e := common.TransportError("read document", err)
				return e
			}
			defer resp.Body.Close()

			b, err := common.CheckResponse(resp, "read document")
			if err != nil {
				return err
			}

			fmt.Println(string(b))
			return nil
		},
	}
	cmd.Flags().StringVar(&collection, "collection", "", "Collection name (default: \"default\")")
	cmd.Flags().StringVar(&key, "key", "", "The document's _key, as list shows it")
	// Deliberately not cmd.MarkFlagRequired("key") — that fires cobra's own
	// generic "required flag(s) not set" error before RunE ever runs, which
	// pre-empts the more specific, hint-carrying message below.
	return cmd
}
