package cli

import (
	"fmt"
	"strings"
)

const (
	codeCanceled           = 1
	codeUnknown            = 2
	codeDeadlineExceeded   = 4
	codeNotFound           = 5
	codeFailedPrecondition = 9
	codeUnimplemented      = 12
	codeInternal           = 13
	codeUnavailable        = 14
	codeUnauthenticated    = 16
)

type usageError string

func (e usageError) Error() string {
	return string(e)
}

type falseResult struct{}

func (falseResult) Error() string {
	return ""
}

type promptAborted struct{}

func (promptAborted) Error() string {
	return ""
}

type rpcError struct {
	code    int
	message string
}

func (e *rpcError) Error() string {
	return e.message
}

func encodeURIComponent(text string) string {
	var out strings.Builder
	for index := 0; index < len(text); index++ {
		b := text[index]
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' ||
			b == '-' || b == '_' || b == '.' || b == '!' || b == '~' || b == '*' || b == '\'' || b == '(' || b == ')' {
			out.WriteByte(b)
		} else {
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

func withToken(rawURL string, token string) string {
	if token == "" {
		token = "TOKEN"
	}
	return strings.Replace(rawURL, "://", "://"+encodeURIComponent(token)+"@", 1)
}
