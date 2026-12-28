package node

import (
	"context"
	"encoding/json"
	"fmt"

	"p2pfs/internal/ipc"
	"p2pfs/internal/state"
)

// PongBody is what a node says about itself in reply to a ping.
type PongBody struct {
	NodeID string           `json:"nodeId"`
	Status state.NodeStatus `json:"status"`
	Peers  int              `json:"peers"`
	Files  int              `json:"files"`
}

// handleTCP serves TCP messages. In secure mode the connection is mutual
// TLS, so the sender's identity is proven by its certificate: a message
// claiming to be from someone else is rejected, and only proven senders
// count as evidence that a peer is alive.
func (n *Node) handleTCP(ctx context.Context, req ipc.Envelope) (ipc.Envelope, error) {
	trusted := n.mat == nil // insecure dev mode trusts the envelope
	if id, ok := ipc.PeerIdentity(ctx); ok {
		if req.From != id {
			return ipc.Envelope{}, fmt.Errorf("sender %q does not match certificate identity %q", req.From, id)
		}
		trusted = true
	}
	return n.dispatch(req, trusted)
}

// handleUDP serves UDP messages. UDP here is unauthenticated (no DTLS), so in
// secure mode it answers pings but never changes state: a spoofed datagram
// can't make a dead peer look alive.
func (n *Node) handleUDP(ctx context.Context, req ipc.Envelope) (ipc.Envelope, error) {
	return n.dispatch(req, n.mat == nil)
}

// dispatch decides what a validated envelope means. It reads and updates
// state only through the Registry.
func (n *Node) dispatch(req ipc.Envelope, trustedSender bool) (ipc.Envelope, error) {
	// Hearing from a known, proven peer is evidence it's alive.
	if trustedSender {
		if _, err := n.reg.Peer(req.From); err == nil {
			_ = n.reg.TouchPeer(req.From, 0)
		}
	}

	switch req.Type {
	case ipc.TypePing:
		snap := n.reg.Snapshot()
		return ipc.Reply(req, n.cfg.NodeID, ipc.TypePong, PongBody{
			NodeID: snap.Self.ID, Status: snap.Self.Status, Peers: len(snap.Peers), Files: len(snap.Files),
		})
	case ipc.TypeHeartbeat:
		return ipc.Reply(req, n.cfg.NodeID, ipc.TypeAck, map[string]string{"nodeId": n.cfg.NodeID})
	case ipc.TypeEcho:
		var body json.RawMessage = req.Body
		if body == nil {
			body = json.RawMessage(`null`)
		}
		return ipc.Envelope{V: ipc.ProtocolVersion, Type: ipc.TypeEchoReply, ID: req.ID, From: n.cfg.NodeID, Body: body}, nil
	default:
		return ipc.Envelope{}, fmt.Errorf("message type %q is not a request", req.Type)
	}
}
