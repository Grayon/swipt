package api

import (
	"context"
	"errors"
	"io/fs"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/automation"
	"github.com/swipt-automation/swipt/internal/fault"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func StatusError(err error) error {
	if err == nil {
		return nil
	}
	if _, isStatus := status.FromError(err); isStatus {
		return err
	}
	code := codes.Unknown
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	case errors.Is(err, automation.ErrInvalid):
		code = codes.InvalidArgument
	case E.IsMulti(err, automation.ErrNotFound, fs.ErrNotExist):
		code = codes.NotFound
	case errors.Is(err, automation.ErrNotAllowed):
		code = codes.PermissionDenied
	case E.IsMulti(err, automation.ErrOutdated, automation.ErrSwipletOutdated, fault.ErrUnsupported),
		errors.As(err, new(*automation.UnsupportedOSError)), errors.As(err, new(*automation.PlatformIncompatibleError)):
		code = codes.FailedPrecondition
	}
	return status.Error(code, automation.Message(err))
}

func revocation(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, errTokenReset) {
		return cause
	}
	return nil
}
