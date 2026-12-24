// Copyright 2026 CNI authors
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

package networkservice

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Dial connects to a network service listening on a Unix-domain socket.
// The caller owns the returned connection and must close it.
func Dial(socketPath string) (*grpc.ClientConn, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("network service socket path must be absolute: %q", socketPath)
	}
	conn, err := grpc.NewClient(
		"unix://"+socketPath,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, fmt.Errorf("create network service connection: %w", err)
	}
	return conn, nil
}

// Client provides runtime-facing network service operations. It does not
// persist lifecycle intent or automatically retry RPCs.
type Client struct {
	conn *grpc.ClientConn
	rpc  NetworkServiceClient
}

// NewClient creates a client for an absolute Unix-domain socket path. The
// connection is established lazily; use GetStatus to check service readiness.
func NewClient(socketPath string) (*Client, error) {
	conn, err := Dial(socketPath)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, rpc: NewNetworkServiceClient(conn)}, nil
}

// Close closes the client's connection.
func (c *Client) Close() error {
	if err := c.conn.Close(); err != nil {
		return fmt.Errorf("close network service connection: %w", err)
	}
	return nil
}

// GetCapabilities returns the service's advertised versions and capabilities.
func (c *Client) GetCapabilities(ctx context.Context) (CapabilitiesInfo, error) {
	resp, err := c.rpc.GetCapabilities(ctx, &GetCapabilitiesRequest{})
	if err != nil {
		return CapabilitiesInfo{}, fmt.Errorf("get network service capabilities: %w", err)
	}
	return CapabilitiesInfo{SupportedVersions: resp.SupportedVersions, Capabilities: resp.Capabilities}, nil
}

// GetStatus returns the service's readiness without interpreting a not-ready
// response as an RPC error.
func (c *Client) GetStatus(ctx context.Context, runtimeID string) (StatusInfo, error) {
	if runtimeID == "" {
		return StatusInfo{}, errors.New("get network service status: runtime ID is required")
	}
	resp, err := c.rpc.GetStatus(ctx, &StatusRequest{RuntimeId: runtimeID})
	if err != nil {
		return StatusInfo{}, fmt.Errorf("get network service status: %w", err)
	}
	return StatusInfo{Ready: resp.Ready, Reason: resp.Reason, Message: resp.Message}, nil
}

// Add configures an attachment. An error does not imply that no resources were
// created; callers must retain the information needed for DEL.
func (c *Client) Add(ctx context.Context, params AddParams) (*Result, error) {
	op, err := operationMessage(params.Operation)
	if err != nil {
		return nil, fmt.Errorf("add attachment: %w", err)
	}
	sandbox, err := sandboxMessage(params.Sandbox)
	if err != nil {
		return nil, fmt.Errorf("add attachment: %w", err)
	}
	runtime, err := runtimeMessage(params.Runtime)
	if err != nil {
		return nil, fmt.Errorf("add attachment: %w", err)
	}
	resp, err := c.rpc.Add(ctx, &AddRequest{Operation: op, Sandbox: sandbox, Network: networkMessage(params.Network), Runtime: runtime})
	if err != nil {
		return nil, fmt.Errorf("add attachment: %w", err)
	}
	result, err := resultFromMessage(resp.GetResult())
	if err != nil {
		return nil, fmt.Errorf("add attachment: invalid response: %w", err)
	}
	return result, nil
}

// Del removes an attachment. A missing namespace or previous result is valid.
func (c *Client) Del(ctx context.Context, params DelParams) error {
	op, err := operationMessage(params.Operation)
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	sandbox, err := sandboxMessage(params.Sandbox)
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	sandbox.NetworkNamespacePath = params.NetworkNamespacePath
	runtime, err := runtimeMessage(params.Runtime)
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	result, err := optionalResultMessage(params.PreviousResult)
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	_, err = c.rpc.Del(ctx, &DelRequest{
		Operation: op, NetworkNamespacePath: params.NetworkNamespacePath,
		PreviousResult: result, Sandbox: sandbox, Network: networkMessage(params.Network), Runtime: runtime,
	})
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	return nil
}

// Check asks the service to verify an attachment.
func (c *Client) Check(ctx context.Context, params CheckParams) error {
	attachment, err := attachmentMessage(params.Attachment)
	if err != nil {
		return fmt.Errorf("check attachment: %w", err)
	}
	sandbox, err := sandboxMessage(params.Sandbox)
	if err != nil {
		return fmt.Errorf("check attachment: %w", err)
	}
	runtime, err := runtimeMessage(params.Runtime)
	if err != nil {
		return fmt.Errorf("check attachment: %w", err)
	}
	result, err := optionalResultMessage(params.PreviousResult)
	if err != nil {
		return fmt.Errorf("check attachment: %w", err)
	}
	_, err = c.rpc.Check(ctx, &CheckRequest{
		Attachment: attachment, Sandbox: sandbox, Network: networkMessage(params.Network),
		Runtime: runtime, PreviousResult: result,
	})
	if err != nil {
		return fmt.Errorf("check attachment: %w", err)
	}
	return nil
}

// GC submits the complete valid attachment inventory for a runtime.
func (c *Client) GC(ctx context.Context, params GCParams) error {
	if params.RuntimeID == "" {
		return errors.New("garbage collect attachments: runtime ID is required")
	}
	if params.ValidAttachments == nil {
		return errors.New("garbage collect attachments: complete inventory is required (use an empty slice when no attachments remain)")
	}
	request := &GCRequest{RuntimeId: params.RuntimeID}
	for i, entry := range params.ValidAttachments {
		if entry.Attachment.RuntimeID != params.RuntimeID {
			return fmt.Errorf("garbage collect attachments: entry %d has a different runtime ID", i)
		}
		attachment, err := attachmentMessage(entry.Attachment)
		if err != nil {
			return fmt.Errorf("garbage collect attachments: entry %d: %w", i, err)
		}
		runtime, err := runtimeMessage(entry.Runtime)
		if err != nil {
			return fmt.Errorf("garbage collect attachments: entry %d: %w", i, err)
		}
		request.ValidAttachments = append(request.ValidAttachments, &ValidAttachment{
			Attachment: attachment, Network: networkMessage(entry.Network), Runtime: runtime,
		})
	}
	if _, err := c.rpc.GC(ctx, request); err != nil {
		return fmt.Errorf("garbage collect attachments: %w", err)
	}
	return nil
}

// GetAttachment returns journaled state, not proof of provider resource health.
func (c *Client) GetAttachment(ctx context.Context, key AttachmentRef) (AttachmentInfo, error) {
	attachment, err := attachmentMessage(key)
	if err != nil {
		return AttachmentInfo{}, fmt.Errorf("get attachment: %w", err)
	}
	resp, err := c.rpc.GetAttachment(ctx, &GetAttachmentRequest{Attachment: attachment})
	if err != nil {
		return AttachmentInfo{}, fmt.Errorf("get attachment: %w", err)
	}
	state, err := stateFromMessage(resp.GetState())
	if err != nil {
		return AttachmentInfo{}, fmt.Errorf("get attachment: invalid response: %w", err)
	}
	var result *Result
	if resp.Result != nil {
		result, err = resultFromMessage(resp.Result)
		if err != nil {
			return AttachmentInfo{}, fmt.Errorf("get attachment: invalid response: %w", err)
		}
	} else if state == Ready {
		return AttachmentInfo{}, errors.New("get attachment: invalid response: ready attachment has no result")
	}
	return AttachmentInfo{State: state, Revision: resp.Revision, Result: result, Reason: resp.Reason}, nil
}
