package nats

// redactedError carries the redacted message of an error and still unwraps to the original for errors.Is and As.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }

// redactError returns err unchanged when its message holds no credentials, else an error with the redacted message.
func redactError(err error, servers string) error {
	if err == nil {
		return nil
	}

	if msg := redactServerError(err, servers); msg != err.Error() {
		return &redactedError{msg: msg, err: err}
	}

	return err
}
