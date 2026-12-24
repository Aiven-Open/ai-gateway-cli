// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config

import "regexp"

var (
	uuidPattern = regexp.MustCompile(
		`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`,
	)
	organizationIDPattern = regexp.MustCompile(`^org[A-Za-z0-9]{1,61}$`)
)

// ValidUUID reports whether s is a canonical hyphenated UUID.
func ValidUUID(s string) bool { return uuidPattern.MatchString(s) }

// ValidOrganizationID reports whether s matches an Aiven organization id: org followed by 1 to 61
// ASCII letters or digits (at most 64 characters in all).
func ValidOrganizationID(s string) bool { return organizationIDPattern.MatchString(s) }
