package utils

import (
	"regexp"
	"strings"
)

var emailPattern = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)

// IsValidEmail validates a non-empty customer email. Callers decide whether an
// email is optional; whitespace around a supplied address is not accepted.
func IsValidEmail(value string) bool {
	return value == strings.TrimSpace(value) && len(value) <= 254 && emailPattern.MatchString(value)
}
