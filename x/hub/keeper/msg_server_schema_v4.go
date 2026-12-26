package keeper

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errNeedsHubSchemaV4 answers the messages of Hub parameter schema version 4 on
// a chain below it. Treasury payments and gateway list changes stay with the
// typed governance contents until then.
var errNeedsHubSchemaV4 = status.Error(codes.Unimplemented, "the message needs Hub parameter schema version 4")
