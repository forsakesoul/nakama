//go:build !darwin

package main

func watchDir(string, chan<- struct{}) (stop func()) { return func() {} }
