//go:build !linux

package childenv

// HideOwn does nothing here. Only Linux shows one program's environment to another through /proc.
func HideOwn() error { return nil }
