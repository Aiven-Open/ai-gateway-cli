// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config

import "regexp"

var organizationIDPattern = regexp.MustCompile(`^org[A-Za-z0-9]{1,61}$`)

// ValidOrganizationID reports whether s matches an Aiven organization id: org followed by 1 to 61
// ASCII letters or digits (at most 64 characters in all).
func ValidOrganizationID(s string) bool { return organizationIDPattern.MatchString(s) }
