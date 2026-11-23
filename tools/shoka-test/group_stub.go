//go:build !linux

package main

func groupStillThere(int) bool { return false }
