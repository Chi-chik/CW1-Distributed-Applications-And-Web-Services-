package rpc

import (
	"context"
	"io"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/security"
	"p2pfs/internal/state"
)

// ChunkSize is the data payload per FetchFile message.
const ChunkSize = 32 << 10

// MaxStreamTime caps one FetchFile stream.
const MaxStreamTime = 60 * time.Second

// FileOpener opens a stored file and returns metadata describing exactly the
// bytes the reader will produce.
type FileOpener func(name string) (io.ReadCloser, state.FileMeta, error)

// GossipHandler merges a peer's view and returns ours.
type GossipHandler func(ctx context.Context, caller string, req *peerv1.GossipRequest) (*peerv1.GossipResponse, error)

// Gossip delegates to the node's gossip engine.
func (s *Server) Gossip(ctx context.Context, req *peerv1.GossipRequest) (*peerv1.GossipResponse, error) {
	if s.OnGossip == nil {
		return nil, status.Error(codes.Unimplemented, "gossip disabled on this node")
	}
	if len(req.GetKnown()) > state.MaxPeers {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d known entries", state.MaxPeers)
	}
	caller := Caller(ctx)
	if caller != "" && req.GetSelf().GetNodeId() != caller {
		// Under mutual TLS a node may only speak for itself.
		return nil, status.Errorf(codes.PermissionDenied, "self.node_id %q does not match certificate %q", req.GetSelf().GetNodeId(), caller)
	}
	return s.OnGossip(ctx, caller, req)
}

// FetchFile streams metadata, then the content in ChunkSize pieces.
func (s *Server) FetchFile(req *peerv1.FetchFileRequest, stream grpc.ServerStreamingServer[peerv1.FileChunk]) error {
	if s.Open == nil {
		return status.Error(codes.Unimplemented, "file transfer disabled on this node")
	}
	if err := state.ValidateName(req.GetName()); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	rc, meta, err := s.Open(req.GetName())
	if err != nil {
		return toStatus(err)
	}
	defer rc.Close()
	if want := req.GetExpectedSha256Hex(); want != "" && want != meta.SHA256 {
		return status.Errorf(codes.FailedPrecondition, "file %q changed since listing", meta.Name)
	}
	if err := stream.Send(&peerv1.FileChunk{Meta: toProto(meta)}); err != nil {
		return err
	}
	buf := make([]byte, ChunkSize)
	for {
		if err := stream.Context().Err(); err != nil {
			return toStatus(err)
		}
		n, err := rc.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&peerv1.FileChunk{Data: buf[:n]}); sendErr != nil {
				return sendErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return status.Error(codes.Internal, "read failed")
		}
	}
}

// streamInterceptor gives streaming RPCs the same treatment as unary ones:
// caller identity, a time cap, panic recovery and a log line.
func streamInterceptor(log *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(ss.Context(), MaxStreamTime)
		defer cancel()
		if pr, ok := peer.FromContext(ctx); ok {
			if ti, ok := pr.AuthInfo.(credentials.TLSInfo); ok {
				id, idErr := security.PeerIdentity(ti.State)
				if idErr != nil {
					return status.Error(codes.Unauthenticated, "client certificate has no valid identity")
				}
				ctx = context.WithValue(ctx, callerKey{}, id)
			}
		}
		defer func() {
			if p := recover(); p != nil {
				log.Error("panic in stream", "method", info.FullMethod, "panic", p)
				err = status.Error(codes.Internal, "internal error")
			}
			log.Info("grpc stream", "method", info.FullMethod, "caller", Caller(ctx),
				"code", status.Code(err).String(), "durationMs", time.Since(start).Milliseconds())
		}()
		return handler(srv, &ctxStream{ServerStream: ss, ctx: ctx})
	}
}

type ctxStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *ctxStream) Context() context.Context { return c.ctx }
