//go:build !darwin || !cgo

package supervise

import "net"

func Run(string, string) error { return ErrUnavailable }

func (*Scope) WatchRoot(*net.UnixConn, int) (*ExitMonitor, error) { return nil, ErrUnavailable }
func (*ExitMonitor) Close() error                                 { return ErrUnavailable }

type unavailableKernel struct{}

func newKernel() kernel                                     { return unavailableKernel{} }
func (unavailableKernel) available() error                  { return ErrUnavailable }
func (unavailableKernel) bootID() (string, error)           { return "", ErrUnavailable }
func (unavailableKernel) self() (process, error)            { return process{}, ErrUnavailable }
func (unavailableKernel) inspect(int) (process, error)      { return process{}, ErrUnavailable }
func (unavailableKernel) exists(uint64) error               { return ErrUnavailable }
func (unavailableKernel) members(uint64) ([]process, error) { return nil, ErrUnavailable }
func (unavailableKernel) signal(process, int) error         { return ErrUnavailable }

func (unavailableKernel) peer(int) ([8]uint32, error) { return [8]uint32{}, ErrUnavailable }
