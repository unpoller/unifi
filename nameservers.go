package unifi

import (
	"encoding/json"
	"fmt"
)

// Nameservers is a list of DNS server addresses.
// Older controllers return plain strings: ["192.0.2.1"]. Newer ones (seen with
// UDM-Pro firmware 6.2.6) return objects:
// [{"address": "192.0.2.1", "in_use": true, "type": "dynamic"}].
// Both forms decode to the plain addresses.
type Nameservers []string

// UnmarshalJSON accepts a list of strings, objects with an address, or a mix of both.
func (n *Nameservers) UnmarshalJSON(b []byte) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(b, &entries); err != nil {
		return fmt.Errorf("json unmarshal nameservers: %w", err)
	}

	if entries == nil { // null
		*n = nil

		return nil
	}

	list := make(Nameservers, 0, len(entries))

	for _, entry := range entries {
		var address string

		if len(entry) > 0 && entry[0] == '{' {
			var server struct {
				Address string `json:"address"`
			}

			if err := json.Unmarshal(entry, &server); err != nil {
				return fmt.Errorf("json unmarshal nameserver: %w", err)
			}

			address = server.Address
		} else if err := json.Unmarshal(entry, &address); err != nil {
			return fmt.Errorf("json unmarshal nameserver: %w", err)
		}

		if address != "" {
			list = append(list, address)
		}
	}

	*n = list

	return nil
}
