package engine

// shortcut: no cross-process lock on Windows, add LockFileEx when Windows support lands.
func lock(string) (func(), error) { return func() {}, nil }
