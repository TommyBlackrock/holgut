package engine

func traceErrorCode(err error) string {
	if err == nil {
		return ""
	}
	return runErrorCode(err)
}
