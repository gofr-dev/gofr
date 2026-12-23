package redis

import (
	"fmt"
	"slices"
	"strings"
)

const (
	// pairLen is the width of a keyword and its value.
	pairLen = 2
	// maxNameLen is the length of "sentinel", the longest command name credentialArgs checks.
	maxNameLen = 8

	kwAuth = "auth"
	kwSet  = "set"
)

// logArgs returns the arguments to put in the query log. With hide set, every
// argument but the command name is masked; otherwise only credential arguments
// (see credentialArgs) are, so a password never reaches the log.
func logArgs(args []any, hide bool) []any {
	if hide {
		return maskCmdArgs(args)
	}

	secret := credentialArgs(args)
	if secret == nil {
		return args
	}

	masked := make([]any, len(args))
	copy(masked, args)

	for i, isSecret := range secret {
		if isSecret {
			masked[i] = redactedArg
		}
	}

	return masked
}

// maskedText renders args joined by spaces, with the marked positions masked.
func maskedText(args []any, secret []bool) string {
	parts := make([]string, len(args))

	for i, arg := range args {
		if secret[i] {
			parts[i] = redactedArg
		} else {
			parts[i] = fmt.Sprint(arg)
		}
	}

	return strings.Join(parts, " ")
}

// argString reads arg as a lower-cased string; ok is false for any other type.
func argString(arg any) (string, bool) {
	switch v := arg.(type) {
	case string:
		return strings.ToLower(v), true
	case []byte:
		return strings.ToLower(string(v)), true
	default:
		return "", false
	}
}

// lowerName writes the command name in arg, ASCII lower-cased, into buf and returns the
// written part. It returns nil for another type or a name longer than buf, which is
// no credential command. It runs for every logged command, so it must not allocate.
func lowerName(buf *[maxNameLen]byte, arg any) []byte {
	switch v := arg.(type) {
	case string:
		return lowerASCII(buf, v)
	case []byte:
		return lowerASCII(buf, v)
	default:
		return nil
	}
}

func lowerASCII[T string | []byte](buf *[maxNameLen]byte, name T) []byte {
	if len(name) > len(buf) {
		return nil
	}

	for i := range len(name) {
		c := name[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}

		buf[i] = c
	}

	return buf[:len(name)]
}

// credentialArgs marks the positions of args that hold a credential, and returns
// nil when there are none (the common case, with no allocation). go-redis sends
// HELLO ... AUTH, or AUTH, itself on every new connection and passes it through
// the hooks, so these are masked even when REDIS_REDACT_ARGS is off.
//
// The rules follow go-redis's own rediscmd.secretArgs, which is unexported, and
// cover AUTH, HELLO, CONFIG SET, ACL SETUSER, MIGRATE and SENTINEL SET/CONFIG SET.
// They are not an exact port: odd option layouts may read a value as a keyword.
func credentialArgs(args []any) []bool {
	if len(args) < pairLen {
		return nil
	}

	var (
		nameBuf [maxNameLen]byte
		secret  []bool
	)

	mark := func(i int) {
		if i >= len(args) {
			return
		}

		if secret == nil {
			secret = make([]bool, len(args))
		}

		secret[i] = true
	}

	// A switch on string(bytes) with constant cases does not allocate.
	switch string(lowerName(&nameBuf, args[0])) {
	case kwAuth:
		mark(len(args) - 1)
	case "hello":
		markHello(args, mark)
	case "config":
		markConfigSet(args, mark)
	case "acl":
		markACLSetUser(args, mark)
	case "migrate":
		markMigrate(args, mark)
	case "sentinel":
		markSentinelSet(args, mark)
		markSentinelConfigSet(args, mark)
	}

	return secret
}

// markHello marks the password of HELLO <ver> [AUTH user pass] [SETNAME name].
func markHello(args []any, mark func(int)) {
	for i := 2; i < len(args); i++ {
		switch kw, _ := argString(args[i]); kw {
		case kwAuth:
			mark(i + pairLen)

			i += 2
		case "setname":
			i++
		}
	}
}

// markConfigSet marks the value of CONFIG SET <param> <value> for secret parameters.
func markConfigSet(args []any, mark func(int)) {
	if sub, _ := argString(args[1]); sub != kwSet {
		return
	}

	secretParams := []string{"requirepass", "masterauth", "tls-key-file-pass", "tls-client-key-file-pass"}

	for i := 2; i+1 < len(args); i += 2 {
		if param, _ := argString(args[i]); slices.Contains(secretParams, param) {
			mark(i + 1)
		}
	}
}

// markACLSetUser marks the password rules (>pass, <pass, #hash, !hash) of ACL SETUSER.
func markACLSetUser(args []any, mark func(int)) {
	if sub, _ := argString(args[1]); sub != "setuser" {
		return
	}

	for i := 3; i < len(args); i++ {
		rule, ok := argString(args[i])
		if ok && len(rule) >= 2 && strings.ContainsRune("><#!", rune(rule[0])) {
			mark(i)
		}
	}
}

// markMigrate marks the AUTH password and the AUTH2 password of MIGRATE, which
// ends at KEYS. The word after AUTH/AUTH2 is a credential even if it reads "auth".
func markMigrate(args []any, mark func(int)) {
	for i := 6; i < len(args); i++ {
		switch kw, _ := argString(args[i]); kw {
		case "keys":
			return
		case kwAuth:
			mark(i + 1)

			i++
		case "auth2":
			mark(i + pairLen)

			i += 2
		}
	}
}

// markSentinelSet marks the value of SENTINEL SET <master> auth-pass <value>.
func markSentinelSet(args []any, mark func(int)) {
	if sub, _ := argString(args[1]); sub != kwSet {
		return
	}

	for i := 3; i < len(args); i++ {
		switch kw, _ := argString(args[i]); kw {
		case "rename-command":
			i += 2
		case "auth-pass":
			mark(i + 1)

			i++
		}
	}
}

// markSentinelConfigSet marks the value of SENTINEL CONFIG SET sentinel-pass <value>.
func markSentinelConfigSet(args []any, mark func(int)) {
	if sub, _ := argString(args[1]); sub != "config" || len(args) < 5 {
		return
	}

	if set, _ := argString(args[2]); set != kwSet {
		return
	}

	for i := 3; i+1 < len(args); i += pairLen {
		if param, _ := argString(args[i]); param == "sentinel-pass" {
			mark(i + 1)
		}
	}
}
