package main

// Pipeline driver skeleton — phases are filled in subsequent commits.

func deliver(cfg *config) int {
	_ = cfg
	return exitOK
}

func resume(out string) int {
	_ = out
	return exitOK
}
