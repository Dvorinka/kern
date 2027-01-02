//go:build windows

package settings

func lockEnvFile(path string) (func(), error) {
	return func() {}, nil
}
