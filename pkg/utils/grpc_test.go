// Copyright 2018-2026 CERN
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// In applying this license, CERN does not waive the privileges and immunities
// granted to it by virtue of its status as an Intergovernmental Organization
// or submit itself to any jurisdiction.

package utils_test

import (
	"context"
	"slices"
	"testing"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	rpc "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"
	"github.com/owncloud/reva/v2/pkg/utils"
	"github.com/owncloud/reva/v2/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"
	"google.golang.org/grpc/metadata"
)

func TestGetServiceUserContextWithContext(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
	}{
		{"without a token", context.Background()},
		{"with the token of a user", ctxpkg.ContextSetToken(metadata.AppendToOutgoingContext(context.Background(), ctxpkg.TokenHeader, "usertoken"), "usertoken")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gwc := &mocks.GatewayAPIClient{}
			gwc.On("Authenticate", mock.Anything, mock.Anything).Return(&gateway.AuthenticateResponse{
				Status: &rpc.Status{Code: rpc.Code_CODE_OK},
				Token:  "servicetoken",
			}, nil)
			callerCtx := metadata.AppendToOutgoingContext(tt.ctx, "other-header", "other-value")
			md, _ := metadata.FromOutgoingContext(callerCtx)
			callerTokens := md.Get(ctxpkg.TokenHeader)

			ctx, err := utils.GetServiceUserContextWithContext(callerCtx, gwc, "serviceuser", "secret")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			md, _ = metadata.FromOutgoingContext(ctx)
			if got := md.Get(ctxpkg.TokenHeader); !slices.Equal(got, []string{"servicetoken"}) {
				t.Errorf("token = %v, want only the token of the service user", got)
			}
			if got := md.Get("other-header"); !slices.Equal(got, []string{"other-value"}) {
				t.Errorf("other-header = %v, want it to be kept", got)
			}
			if got, _ := ctxpkg.ContextGetToken(ctx); got != "servicetoken" {
				t.Errorf("context token = %q, want the token of the service user", got)
			}
			// the context of the caller is not changed
			callerMD, _ := metadata.FromOutgoingContext(callerCtx)
			if got := callerMD.Get(ctxpkg.TokenHeader); !slices.Equal(got, callerTokens) {
				t.Errorf("token of the caller = %v, want it unchanged %v", got, callerTokens)
			}
			gwc.AssertExpectations(t)
		})
	}
}

func TestGetServiceUserContextWithContextWithoutMetadata(t *testing.T) {
	gwc := &mocks.GatewayAPIClient{}
	gwc.On("Authenticate", mock.Anything, mock.Anything).Return(&gateway.AuthenticateResponse{
		Status: &rpc.Status{Code: rpc.Code_CODE_OK},
		Token:  "servicetoken",
	}, nil)

	ctx, err := utils.GetServiceUserContextWithContext(context.Background(), gwc, "serviceuser", "secret")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	md, _ := metadata.FromOutgoingContext(ctx)
	if got := md.Get(ctxpkg.TokenHeader); !slices.Equal(got, []string{"servicetoken"}) {
		t.Errorf("token = %v, want only the token of the service user", got)
	}
}
