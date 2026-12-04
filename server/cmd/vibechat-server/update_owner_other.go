//go:build !unix

package main

func chownLikeDir(file, dir string) {}
