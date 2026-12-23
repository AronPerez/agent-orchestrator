package persistenthost

// hostExitedError: the host is proven gone, what it started is not.
type hostExitedError struct {
	pid int
	err error
}

func (e *hostExitedError) Error() string { return e.err.Error() }
func (e *hostExitedError) Unwrap() error { return e.err }

// OnlyHostExited reports whether gone hosts are all that failed in err, and a pid.
func OnlyHostExited(err error) (int, bool) {
	switch e := err.(type) { //nolint:errorlint // Every branch of the tree must qualify, unlike errors.As.
	case *hostExitedError:
		return e.pid, true
	case interface{ Unwrap() error }:
		return OnlyHostExited(e.Unwrap())
	case interface{ Unwrap() []error }:
		pid, only := 0, false
		for _, cause := range e.Unwrap() {
			if pid, only = OnlyHostExited(cause); !only {
				break
			}
		}
		return pid, only
	}
	return 0, false
}
