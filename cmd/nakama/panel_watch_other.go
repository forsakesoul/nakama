//go:build !darwin

package main

func watchDir(*app, string, chan<- struct{}) (stop func()) { return func() {} }
