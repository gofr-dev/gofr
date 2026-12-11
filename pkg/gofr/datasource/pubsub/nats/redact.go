package nats

import (
	"fmt"
	"net/url"
	"strings"
)

const redacted = "REDACTED"

// redactServerURL returns the NATS server string with credentials removed so it is safe to log or report.
// A NATS server string may be a comma-separated list, and entries may omit the scheme.
// Userinfo (user:password or a token) and any query are replaced by REDACTED, and the fragment is dropped.
// A string without userinfo, query or fragment is returned unchanged.
func redactServerURL(servers string) string {
	if !strings.ContainsAny(servers, "@?#") {
		return servers
	}

	parts := strings.Split(servers, ",")
	for i, p := range parts {
		parts[i] = redactEntry(strings.TrimSpace(p))
	}

	return strings.Join(parts, ",")
}

func redactEntry(entry string) string {
	if !strings.ContainsAny(entry, "@?#") {
		return entry
	}

	u, err := url.Parse(entry)
	if err != nil || u.Host == "" {
		return redactUnparsed(entry)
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

// redactUnparsed handles entries url.Parse rejects or reads without a host (e.g. a schemeless user:pass@host:port).
func redactUnparsed(entry string) string {
	at := strings.LastIndex(entry, "@")
	if at < 0 {
		if i := strings.IndexAny(entry, "?#"); i >= 0 {
			entry = entry[:i]
		}

		return entry
	}

	prefix := ""
	if i := strings.Index(entry, "://"); i >= 0 && i < at {
		prefix = entry[:i+3]
	}

	rest := entry[at:]
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}

	return prefix + redacted + rest
}

// redactServerError returns err's message with every credentialed entry of servers replaced by its redacted form.
// A URL that url.Parse rejects is quoted verbatim in the library's error, userinfo included, so the message is
// cleaned before it is logged.
func redactServerError(err error, servers string) string {
	msg := err.Error()

	for _, p := range strings.Split(servers, ",") {
		msg = redactInMessage(msg, strings.TrimSpace(p))
	}

	return msg
}

func redactInMessage(msg, entry string) string {
	redactedEntry := redactEntry(entry)
	if entry == "" || redactedEntry == entry {
		return msg
	}

	// url.Parse errors quote the raw entry and may echo a slice of the userinfo (e.g. invalid port ":p").
	if _, perr := url.Parse(entry); perr != nil {
		msg = strings.ReplaceAll(msg, perr.Error(), fmt.Sprintf("parse %q: invalid URL", redactedEntry))
	}

	msg = strings.ReplaceAll(msg, entry, redactedEntry)

	if at := strings.LastIndex(entry, "@"); at > 0 {
		start := 0
		if i := strings.Index(entry, "://"); i >= 0 && i < at {
			start = i + 3
		}

		if secret := entry[start:at]; secret != "" {
			msg = strings.ReplaceAll(msg, secret, redacted)
		}
	}

	return msg
}
