// domains.go — the `domain` blocks in `edge`: the hosts a file declares, and the
// ones the slice holds.
//
// An apply adds a declared host the slice lacks and removes none. The person then
// sets the DNS record `drift apply` prints (reportAddedDomains) and runs `drift
// slice domain verify <host>`, which needs that record to be live.
package project

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ondrift/cloud/cli/common"
)

// liveDomain is one row of the platform's GET /ops/slice/domain.
type liveDomain struct {
	Host string `json:"host"`
	// Status is where the domain stands: pending, failed, verified or live.
	Status string `json:"status"`
	// StatusDetail is the platform's reason for the status, as for a domain whose
	// DNS record it did not find.
	StatusDetail string `json:"status_detail"`
	// Wildcard is whether every subdomain of Host routes to the slice. The
	// platform leaves it out when it is off.
	Wildcard bool `json:"wildcard"`
	// TXTToken is what the DNS record that proves the domain holds.
	TXTToken string `json:"txt_token"`
}

// declaredDomain is one host the Driftfile declares, and whether its block asks
// for a wildcard.
type declaredDomain struct {
	Host     string
	Wildcard bool
}

// declaredDomains is the hosts the Driftfile declares, in the file's order and
// lowercased, because that is how the slice stores a host. A host the file
// declares twice is one.
func declaredDomains(m *Manifest) []declaredDomain {
	var out []declaredDomain
	seen := map[string]bool{}
	for _, d := range m.Slice().Entries("host", "edge", "domains") {
		host := strings.ToLower(strings.TrimSpace(d.Str("host")))
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		wildcard, _ := d["wildcard"].(bool)
		out = append(out, declaredDomain{Host: host, Wildcard: wildcard})
	}
	return out
}

func fetchLiveDomains() ([]liveDomain, error) {
	resp, err := common.DoRequest(http.MethodGet, common.APIBaseURL+"/ops/slice/domain", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := common.CheckResponse(resp, "list domains")
	if err != nil {
		return nil, err
	}
	var out []liveDomain
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}
