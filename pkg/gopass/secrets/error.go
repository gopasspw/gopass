package secrets

// PermanentError signals that parsing should not attempt other formats.
type PermanentError struct {
	Err error
}

// Error returns the underlying error.
func (p *PermanentError) Error() string {
	if p == nil || p.Err == nil {
		return ""
	}

	return p.Err.Error()
}

// Unwrap returns the underlying error.
func (p *PermanentError) Unwrap() error {
	if p == nil {
		return nil
	}

	return p.Err
}

// SafeStr returns a redacted string safe for debug logs so secret parse errors
// do not leak plaintext content unless GOPASS_DEBUG_LOG_SECRETS is enabled.
func (p *PermanentError) SafeStr() string {
	return "permanent parse error (elided)"
}
