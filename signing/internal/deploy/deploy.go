// Package deploy uploads and deploys function code with the Scaleway SDK.
package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

// VersionVar holds the deployed release version in a function's
// environment.
const VersionVar = "CODE_VERSION"

// Functions deploys functions in one region.
type Functions struct {
	API    *function.API
	Region scw.Region
	HTTP   *http.Client
	// Timeout bounds the wait for a build.
	Timeout time.Duration
	// Pause is how long a change takes to show in a function's status:
	// the wait before the first look.
	Pause time.Duration
	// Say, if set, is told each step of a deployment and how each wait for
	// a build ended, for a person watching: a build takes minutes, and the
	// waits print nothing.
	Say func(format string, args ...any)
}

func (f *Functions) say(format string, args ...any) {
	if f.Say != nil {
		f.Say(format, args...)
	}
}

// New returns Functions using client's credentials.
func New(client *scw.Client, region scw.Region) *Functions {
	return &Functions{
		API:     function.NewAPI(client),
		Region:  region,
		HTTP:    &http.Client{Timeout: 5 * time.Minute},
		Timeout: 10 * time.Minute,
		Pause:   5 * time.Second,
	}
}

// Get returns the function id.
func (f *Functions) Get(ctx context.Context, id string) (*function.Function, error) {
	return f.API.GetFunction(&function.GetFunctionRequest{Region: f.Region, FunctionID: id}, scw.WithContext(ctx))
}

// Runtimes lists the runtimes Scaleway offers in the region.
func (f *Functions) Runtimes(ctx context.Context) ([]*function.Runtime, error) {
	resp, err := f.API.ListFunctionRuntimes(&function.ListFunctionRuntimesRequest{Region: f.Region}, scw.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	return resp.Runtimes, nil
}

// Deploy uploads zip as fn's code, sets runtime and CODE_VERSION=version,
// and starts a build, like Scaleway's Terraform provider: update the
// settings, wait until the function is out of any build that started,
// upload, deploy. Other settings, variables and secrets stay as they are.
// Wait for the build with WaitReady.
func (f *Functions) Deploy(ctx context.Context, fn *function.Function, zip []byte, version, runtime string) error {
	env := maps.Clone(fn.EnvironmentVariables)
	if env == nil {
		env = map[string]string{}
	}
	env[VersionVar] = version
	f.say("%s: setting %s=%s and runtime %s, then waiting for the build that starts", fn.Name, VersionVar, version, runtime)
	// Runtime, privacy and HTTP option have no "unchanged" value in the
	// SDK, so they are always sent.
	_, err := f.API.UpdateFunction(&function.UpdateFunctionRequest{
		Region:               f.Region,
		FunctionID:           fn.ID,
		EnvironmentVariables: &env,
		Runtime:              function.FunctionRuntime(runtime),
		Privacy:              fn.Privacy,
		HTTPOption:           fn.HTTPOption,
	}, scw.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("updating %s: %w", fn.Name, err)
	}
	if err := f.settle(ctx, fn); err != nil {
		return err
	}
	f.say("%s: uploading the code and building it", fn.Name)
	up, err := f.API.GetFunctionUploadURL(&function.GetFunctionUploadURLRequest{
		Region: f.Region, FunctionID: fn.ID, ContentLength: uint64(len(zip)),
	}, scw.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("upload URL for %s: %w", fn.Name, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, up.URL, bytes.NewReader(zip))
	if err != nil {
		return err
	}
	for k, vs := range up.Headers {
		if vs != nil {
			for _, v := range *vs {
				req.Header.Add(k, v)
			}
		}
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		// The upload URL is signed: whoever has it can upload code until it
		// expires, and this error goes to logs and traces.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("uploading the code of %s: %w", fn.Name, err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("uploading the code of %s: %s", fn.Name, resp.Status)
	}
	return f.Redeploy(ctx, fn.ID)
}

// settle waits until fn is in no transient state, whatever the outcome; an
// update can start a build of its own.
func (f *Functions) settle(ctx context.Context, fn *function.Function) error {
	start := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(f.Pause):
	}
	interval, timeout := 5*time.Second, f.Timeout
	now, err := f.API.WaitForFunction(&function.WaitForFunctionRequest{
		Region: f.Region, FunctionID: fn.ID, Timeout: &timeout, RetryInterval: &interval,
	}, scw.WithContext(ctx))
	if err == nil {
		f.say("%s: %s after %s", fn.Name, now.Status, time.Since(start).Round(time.Second))
	}
	return err
}

// Redeploy builds and deploys fn's current code and settings again,
// which also picks up the runtime's latest patches.
func (f *Functions) Redeploy(ctx context.Context, id string) error {
	if _, err := f.API.DeployFunction(&function.DeployFunctionRequest{Region: f.Region, FunctionID: id}, scw.WithContext(ctx)); err != nil {
		return fmt.Errorf("deploying %s: %w", id, err)
	}
	return nil
}

// WaitReady waits for a build to end and fails unless the function is
// ready.
func (f *Functions) WaitReady(ctx context.Context, id string) (*function.Function, error) {
	start := time.Now()
	interval := 10 * time.Second
	timeout := f.Timeout
	// Give the build a moment to leave "ready" before the first look.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(f.Pause):
	}
	fn, err := f.API.WaitForFunction(&function.WaitForFunctionRequest{
		Region: f.Region, FunctionID: id, Timeout: &timeout, RetryInterval: &interval,
	}, scw.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("waiting for %s: %w", id, err)
	}
	f.say("%s: %s after %s", fn.Name, fn.Status, time.Since(start).Round(time.Second))
	if fn.Status != function.FunctionStatusReady {
		msg := ""
		if fn.ErrorMessage != nil {
			msg = ": " + *fn.ErrorMessage
		}
		return fn, fmt.Errorf("%s is %s%s", fn.Name, fn.Status, msg)
	}
	return fn, nil
}

// SetSecrets sets fn's secret variables in secrets, deleting those whose
// value is nil, and starts a build so they apply. Other variables and
// secrets stay as they are. Wait for the build with WaitReady. The values
// never appear in an error.
func (f *Functions) SetSecrets(ctx context.Context, fn *function.Function, secrets map[string]*string) error {
	var list []*function.Secret
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		list = append(list, &function.Secret{Key: k, Value: secrets[k]})
	}
	f.say("%s: setting the secrets, then waiting for the build that starts", fn.Name)
	_, err := f.API.UpdateFunction(&function.UpdateFunctionRequest{
		Region:                     f.Region,
		FunctionID:                 fn.ID,
		Runtime:                    fn.Runtime,
		Privacy:                    fn.Privacy,
		HTTPOption:                 fn.HTTPOption,
		SecretEnvironmentVariables: list,
	}, scw.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("setting the secrets of %s: %w", fn.Name, err)
	}
	if err := f.settle(ctx, fn); err != nil {
		return err
	}
	f.say("%s: building it again", fn.Name)
	return f.Redeploy(ctx, fn.ID)
}
