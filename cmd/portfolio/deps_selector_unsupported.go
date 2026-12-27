//go:build (!linux && !darwin) || android || ios

package main

// Refuse without touching the selector on unqualified platforms.
func checkTargetFile(string) scanRefusal { return invalidSelector }
