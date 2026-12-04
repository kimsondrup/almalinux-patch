// Package scwclient makes the Scaleway API clients, every one of them, with
// the SDK's debug log off. In debug mode, which SCW_DEBUG turns on, the SDK
// writes every request and response whole to stderr, and those carry API
// secret keys (CreateAPIKey's answer, a function's secret variables), the
// Sentry key and signatures.
package scwclient

import (
	"log"

	"github.com/scaleway/scaleway-sdk-go/logger"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

// New returns scw.NewClient(opts...), first giving the SDK a logger that
// drops debug and info messages and writes warnings and errors to the
// standard logger. The SDK asks its logger whether to dump requests when a
// client is made, so this has to come first.
func New(opts ...scw.ClientOption) (*scw.Client, error) {
	logger.SetLogger(quiet{})
	return scw.NewClient(opts...)
}

type quiet struct{}

func (quiet) Debugf(string, ...any) {}
func (quiet) Infof(string, ...any)  {}
func (quiet) Warningf(format string, args ...any) {
	log.Printf("scaleway-sdk-go: WARNING: "+format, args...)
}
func (quiet) Errorf(format string, args ...any) {
	log.Printf("scaleway-sdk-go: ERROR: "+format, args...)
}
func (quiet) ShouldLog(level logger.LogLevel) bool { return level >= logger.LogLevelWarning }
