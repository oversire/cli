package settings

import (
	"fmt"
	"regexp"
	"strings"
)

// LoginAccountName is the reserved name of the Mac login row of the prices: the usage with no defined account.
const LoginAccountName = "login"

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// CheckAccountName tells if name is a valid Claude defined-account name: 1 to 48 characters,
// a lower-case letter, a digit or a hyphen, and not the reserved name "login".
func CheckAccountName(name string) error {
	if name == LoginAccountName {
		return fmt.Errorf("The account name %q is reserved.", name) //nolint:staticcheck // a person reads the text
	}
	if !accountName.MatchString(name) {
		return fmt.Errorf("The Claude account name %q is not valid: use 1 to 48 lower-case letters, digits or hyphens.", name) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// ParseArtifactTarget splits a target into its kind and its account. A bare "claude" is valid
// here: --to claude resolves the account later. Errors name the valid targets.
func ParseArtifactTarget(s string) (kind, account string, err error) {
	switch s {
	case "mac":
		return "mac", "", nil
	case "claude":
		return "claude", "", nil
	}
	if rest, ok := strings.CutPrefix(s, "claude:"); ok {
		if err := CheckAccountName(rest); err != nil {
			return "", "", err
		}
		return "claude", rest, nil
	}
	return "", "", fmt.Errorf("The target %q is not mac, claude or claude:<name>.", s) //nolint:staticcheck // a person reads the text
}
