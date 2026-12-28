package nats

import (
	"fmt"
	"net/url"
	"strings"
)

const redacted = "REDACTED"

// redactServerURL returns the NATS server string with credentials removed so it is safe to log or report.
// A NATS server string may be a comma-separated list, and entries may omit the scheme.
// The password of user:password and the whole userinfo of a bare token are replaced by REDACTED, as is any query.
// The fragment is dropped.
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

	if cutShort(u) {
		return redactUnparsed(entry)
	}

	if u.User != nil {
		u.User = redactUser(u.User)
	}

	if u.RawQuery != "" {
		u.RawQuery = redacted
	}

	u.Fragment = ""
	u.RawFragment = ""

	return u.String()
}

// cutShort reports an '@' after the authority: a '/', '?' or '#' in the password ended the userinfo early and the
// rest of the secret sits in the path, query or fragment. Such an entry is treated as unparsed, hiding a harmless '@' too.
func cutShort(u *url.URL) bool {
	return strings.Contains(u.Path+"?"+u.RawQuery+"#"+u.Fragment, "@")
}

// redactUser keeps the user name and hides the password; a user without a password is a token and is hidden whole.
func redactUser(u *url.Userinfo) *url.Userinfo {
	if _, ok := u.Password(); ok {
		return url.UserPassword(u.Username(), redacted)
	}

	return url.User(redacted)
}

// redactUserinfo is redactUser for raw userinfo text that url.Parse could not read.
func redactUserinfo(userinfo string) string {
	if i := strings.Index(userinfo, ":"); i >= 0 {
		return userinfo[:i+1] + redacted
	}

	return redacted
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

	userinfo := entry[len(prefix):at]

	rest := entry[at:]
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}

	return prefix + redactUserinfo(userinfo) + rest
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

// redactCutHost hides what url.Parse read as the host of a cut-short password; the library echoes it in its errors.
func redactCutHost(msg, entry string) string {
	u, err := url.Parse(entry)
	if err != nil || !cutShort(u) || len(u.Host) < 2 {
		return msg
	}

	return strings.ReplaceAll(msg, u.Host, redactUserinfo(u.Host))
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

	msg = redactCutHost(msg, entry)

	if at := strings.LastIndex(entry, "@"); at > 0 {
		start := 0
		if i := strings.Index(entry, "://"); i >= 0 && i < at {
			start = i + 3
		}

		if secret := entry[start:at]; secret != "" {
			msg = strings.ReplaceAll(msg, secret, redactUserinfo(secret))
		}
	}

	return msg
}
