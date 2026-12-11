package elasticsearch

import (
	"fmt"
	"net/url"
	"strings"
)

const redacted = "REDACTED"

// redactAddresses returns the addresses with credentials removed so they are safe to log or report.
// Userinfo (user:password) and any query are replaced by REDACTED, and the fragment is dropped.
// An address without userinfo, query or fragment is returned unchanged.
func redactAddresses(addresses []string) []string {
	if addresses == nil {
		return nil
	}

	out := make([]string, len(addresses))
	for i, a := range addresses {
		out[i] = redactAddress(a)
	}

	return out
}

func redactAddress(address string) string {
	if !strings.ContainsAny(address, "@?#") {
		return address
	}

	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return redactUnparsed(address)
	}

	if u.User != nil {
		u.User = url.User(redacted)
	}

	if u.RawQuery != "" {
		u.RawQuery = redacted
	}

	u.Fragment = ""
	u.RawFragment = ""

	return u.String()
}

// redactUnparsed handles addresses url.Parse rejects or reads without a host.
func redactUnparsed(address string) string {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		if i := strings.IndexAny(address, "?#"); i >= 0 {
			address = address[:i]
		}

		return address
	}

	prefix := ""
	if i := strings.Index(address, "://"); i >= 0 && i < at {
		prefix = address[:i+3]
	}

	rest := address[at:]
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}

	return prefix + redacted + rest
}

// redactAddressesError returns err's message with every credentialed address replaced by its redacted form.
// A URL that url.Parse rejects is quoted verbatim in the client's error, userinfo included, so the message is
// cleaned before it is logged.
func redactAddressesError(err error, addresses []string) string {
	msg := err.Error()

	for _, a := range addresses {
		msg = redactInMessage(msg, a)
	}

	return msg
}

func redactInMessage(msg, address string) string {
	redactedAddress := redactAddress(address)
	if address == "" || redactedAddress == address {
		return msg
	}

	// url.Parse errors quote the raw address and may echo a slice of the userinfo (e.g. invalid port ":p").
	if _, perr := url.Parse(address); perr != nil {
		msg = strings.ReplaceAll(msg, perr.Error(), fmt.Sprintf("parse %q: invalid URL", redactedAddress))
	}

	msg = strings.ReplaceAll(msg, address, redactedAddress)

	if at := strings.LastIndex(address, "@"); at > 0 {
		start := 0
		if i := strings.Index(address, "://"); i >= 0 && i < at {
			start = i + 3
		}

		if secret := address[start:at]; secret != "" {
			msg = strings.ReplaceAll(msg, secret, redacted)
		}
	}

	return msg
}
