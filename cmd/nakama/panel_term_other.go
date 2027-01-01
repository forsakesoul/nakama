//go:build !darwin

package main

import (
	"errors"
	"io"
	"os"
)

// 非 darwin 不打开面板。
func realStdoutIsTTY() bool { return false }

type panelTerm struct{ in, out *os.File }

func (t *panelTerm) enter() error                         { return errors.New("unsupported") }
func (t *panelTerm) leave()                               {}
func (t *panelTerm) read([]byte, bool) (int, error)       { return 0, errors.New("unsupported") }
func (t *panelTerm) wake()                                {}
func (t *panelTerm) lineReader(<-chan struct{}) io.Reader { return t.in }
func (t *panelTerm) size() (int, int)                     { return 80, 24 }
func (t *panelTerm) suspend()                             {}
func (t *panelTerm) flush()                               {}
func (t *panelTerm) signals() (chan os.Signal, func()) {
	return make(chan os.Signal), func() {}
}
func (t *panelTerm) handle(os.Signal) bool { return false }

func continued(os.Signal) bool { return false }
