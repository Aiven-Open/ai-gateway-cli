// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes

// SetManagedConfig points the system configuration at path until the returned function runs.
func SetManagedConfig(path string) func() {
	old := managedConfig
	managedConfig = path
	return func() { managedConfig = old }
}
