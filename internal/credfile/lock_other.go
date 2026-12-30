//go:build !unix

package credfile

func lockFile(string) (func(), error) {
	return func() {}, nil
}

func syncDir(string) {}
