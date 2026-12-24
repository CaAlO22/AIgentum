//go:build !windows

package config

func lookupPersistentEnv(name string) (string, string, bool) {
	return "", "", false
}

func persistentEnvIsSetMaps() (map[string]bool, map[string]bool) {
	return map[string]bool{}, map[string]bool{}
}
