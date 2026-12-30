package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

const (
	defaultFileName         = "/.env"
	defaultOverrideFileName = "/.local.env"
)

// The kinds of parse error that are logged, without the quoted part of the file (see loadError).
var (
	errUnterminatedValue = errors.New("unterminated quoted value")
	errVariableName      = errors.New("unexpected character in variable name")
	errInvalidFile       = errors.New("invalid file format")
)

type EnvLoader struct {
	logger logger
}

type logger interface {
	Warnf(format string, a ...any)
	Infof(format string, a ...any)
	Debugf(format string, a ...any)
	Fatalf(format string, a ...any)
}

func NewEnvFile(configFolder string, logger logger) Config {
	conf := &EnvLoader{logger: logger}
	conf.read(configFolder)

	return conf
}

func (e *EnvLoader) read(folder string) {
	var (
		defaultFile  = folder + defaultFileName
		overrideFile = folder + defaultOverrideFileName
		env          = e.Get("APP_ENV")
	)

	// Only Capture initial system environment before any file loading
	initialEnv := e.captureInitialEnv()

	err := godotenv.Load(defaultFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.logger.Fatalf("Failed to load config from file: %v, Err: %v", defaultFile, loadError(err))
		}

		e.logger.Warnf("Failed to load config from file: %v, Err: %v", defaultFile, loadError(err))
	} else {
		e.logger.Infof("Loaded config from file: %v", defaultFile)
	}

	if env != "" {
		// If 'APP_ENV' is set to x, then GoFr will read '.env' from configs directory, and then it will be overwritten
		// by configs present in file '.x.env'
		overrideFile = fmt.Sprintf("%s/.%s.env", folder, env)
	}

	err = godotenv.Overload(overrideFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.logger.Fatalf("Failed to load config from file: %v, Err: %v", overrideFile, loadError(err))
		}
	} else {
		e.logger.Infof("Loaded config from file: %v", overrideFile)
	}

	// Reload system environment variables to ensure they take precedence over values loaded from files.
	// This is required because Overload replaces the original system variables, which we need to restore.
	for key, envVar := range initialEnv {
		os.Setenv(key, envVar)
	}
}

// loadError returns err without the text of the config file. A parse error of godotenv quotes the part
// it could not read, up to the rest of the file, and that part can hold a password.
func loadError(err error) error {
	var pathErr *fs.PathError

	// The file could not be opened or read, so the error holds only its path and the reason.
	if errors.As(err, &pathErr) {
		return err
	}

	switch msg := err.Error(); {
	case strings.HasPrefix(msg, "unterminated quoted value"):
		return errUnterminatedValue
	case strings.HasPrefix(msg, "unexpected character"):
		return errVariableName
	default:
		return errInvalidFile
	}
}

// captureInitialEnv captures the initial system environment keys.
func (*EnvLoader) captureInitialEnv() map[string]string {
	initialEnv := make(map[string]string)

	for _, envVar := range os.Environ() {
		key, value, found := strings.Cut(envVar, "=")
		if found {
			initialEnv[key] = value
		}
	}

	return initialEnv
}

func (*EnvLoader) Get(key string) string {
	return os.Getenv(key)
}

func (*EnvLoader) GetOrDefault(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}

	return defaultValue
}
