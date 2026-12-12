// Package logging provides logging functionalities for GoFr applications.
package logging

import (
	"strings"
)

// Quoted JSON forms of the level names, returned by MarshalJSON.
//
//nolint:gochecknoglobals // read-only, shared so MarshalJSON allocates nothing per log line.
var (
	jsonDEBUG  = []byte(`"DEBUG"`)
	jsonINFO   = []byte(`"INFO"`)
	jsonNOTICE = []byte(`"NOTICE"`)
	jsonWARN   = []byte(`"WARN"`)
	jsonERROR  = []byte(`"ERROR"`)
	jsonFATAL  = []byte(`"FATAL"`)
)

// Level represents different logging levels.
type Level int

const (
	DEBUG Level = iota + 1
	INFO
	NOTICE
	WARN
	ERROR
	FATAL
)

// String constants for logging levels.
const (
	levelDEBUG  = "DEBUG"
	levelINFO   = "INFO"
	levelNOTICE = "NOTICE"
	levelWARN   = "WARN"
	levelERROR  = "ERROR"
	levelFATAL  = "FATAL"
)

// String returns the string representation of the log level.
func (l Level) String() string {
	switch l {
	case DEBUG:
		return levelDEBUG
	case INFO:
		return levelINFO
	case NOTICE:
		return levelNOTICE
	case WARN:
		return levelWARN
	case ERROR:
		return levelERROR
	case FATAL:
		return levelFATAL
	default:
		return ""
	}
}

//nolint:mnd // Color codes are sent as numbers
func (l Level) color() uint {
	switch l {
	case ERROR, FATAL:
		return 160
	case WARN, NOTICE:
		return 220
	case INFO:
		return 6
	case DEBUG:
		return 8
	default:
		return 37
	}
}

// MarshalJSON returns the quoted level name. The bytes are precomputed, one per level: building a
// buffer here cost an allocation on every log line. Callers must not modify the returned slice;
// encoding/json copies a Marshaler's output, and the capacity is capped so an append cannot write
// into the shared array.
func (l Level) MarshalJSON() ([]byte, error) {
	switch l {
	case DEBUG:
		return jsonDEBUG[:len(jsonDEBUG):len(jsonDEBUG)], nil
	case INFO:
		return jsonINFO[:len(jsonINFO):len(jsonINFO)], nil
	case NOTICE:
		return jsonNOTICE[:len(jsonNOTICE):len(jsonNOTICE)], nil
	case WARN:
		return jsonWARN[:len(jsonWARN):len(jsonWARN)], nil
	case ERROR:
		return jsonERROR[:len(jsonERROR):len(jsonERROR)], nil
	case FATAL:
		return jsonFATAL[:len(jsonFATAL):len(jsonFATAL)], nil
	default:
		return []byte(`""`), nil
	}
}

// GetLevelFromString converts a string to a logging level.
func GetLevelFromString(level string) Level {
	switch strings.ToUpper(level) {
	case levelDEBUG:
		return DEBUG
	case levelINFO:
		return INFO
	case levelNOTICE:
		return NOTICE
	case levelWARN:
		return WARN
	case levelERROR:
		return ERROR
	case levelFATAL:
		return FATAL
	default:
		return INFO
	}
}
