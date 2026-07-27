package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

var (
	ErrNodeAlreadyExists   = errors.New("node already exists")
	ErrNodeInvalid         = errors.New("node configuration is invalid")
	ErrNodeNotFound        = errors.New("node not found")
	ErrNoNodeAvailable     = errors.New("no node available")
	ErrNodeUnauthenticated = errors.New("node authentication failed")
)

const nodeSecretBytes = 32

// NodeStore is the persistence boundary for node administration and fixed
// user assignment.
type NodeStore interface {
	WithTx(context.Context, func(store.Tx) error) error
	CreateNode(context.Context, domain.Node, []byte) error
	GetNode(context.Context, string) (domain.Node, error)
	ListNodes(context.Context) ([]domain.Node, error)
	UpdateNode(context.Context, domain.Node) (domain.Node, error)
	SetNodeHealth(context.Context, string, []byte, bool) (domain.Node, error)
}

type RegisterNodeInput struct {
	ID                   string
	SMTPHostname         string
	IMAPHostname         string
	MailboxCapacity      int
	AcceptingAssignments bool
}

type UpdateNodeInput struct {
	SMTPHostname         *string
	IMAPHostname         *string
	MailboxCapacity      *int
	AcceptingAssignments *bool
}

type NodeService struct {
	nodes NodeStore
	clock clock.Clock
}

func NewNodeService(nodes NodeStore, timeSource clock.Clock) (*NodeService, error) {
	if nodes == nil || timeSource == nil {
		return nil, fmt.Errorf("node service dependencies are required")
	}
	return &NodeService{nodes: nodes, clock: timeSource}, nil
}

// Register stores a node with a new one-time-visible credential. The caller
// must deliver Secret securely because it cannot be recovered later.
func (s *NodeService) Register(ctx context.Context, input RegisterNodeInput) (domain.Node, error) {
	node, err := validatedNode(input)
	if err != nil {
		return domain.Node{}, err
	}
	secret, err := domain.Generate(nodeSecretBytes)
	if err != nil {
		return domain.Node{}, fmt.Errorf("generate node secret: %w", err)
	}
	node.CreatedAt = s.clock.Now()
	digest := sha256.Sum256([]byte(secret))
	if err := s.nodes.CreateNode(ctx, node, digest[:]); errors.Is(err, store.ErrAlreadyExists) {
		return domain.Node{}, ErrNodeAlreadyExists
	} else if err != nil {
		return domain.Node{}, fmt.Errorf("register node: %w", err)
	}
	node.Secret = secret
	return node, nil
}

func (s *NodeService) List(ctx context.Context) ([]domain.Node, error) {
	nodes, err := s.nodes.ListNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	return nodes, nil
}

func (s *NodeService) Update(ctx context.Context, id string, input UpdateNodeInput) (domain.Node, error) {
	if strings.TrimSpace(id) == "" || id != strings.TrimSpace(id) {
		return domain.Node{}, fmt.Errorf("%w: node ID is required", ErrNodeInvalid)
	}
	node, err := s.nodes.GetNode(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Node{}, ErrNodeNotFound
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("find node: %w", err)
	}
	if input.SMTPHostname != nil {
		node.SMTPHostname = *input.SMTPHostname
	}
	if input.IMAPHostname != nil {
		node.IMAPHostname = *input.IMAPHostname
	}
	if input.MailboxCapacity != nil {
		node.MailboxCapacity = *input.MailboxCapacity
	}
	if input.AcceptingAssignments != nil {
		node.AcceptingAssignments = *input.AcceptingAssignments
	}
	validated, err := validatedNode(RegisterNodeInput{
		ID: node.ID, SMTPHostname: node.SMTPHostname, IMAPHostname: node.IMAPHostname,
		MailboxCapacity: node.MailboxCapacity, AcceptingAssignments: node.AcceptingAssignments,
	})
	if err != nil {
		return domain.Node{}, err
	}
	updated, err := s.nodes.UpdateNode(ctx, validated)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Node{}, ErrNodeNotFound
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("update node: %w", err)
	}
	return updated, nil
}

// ReportHealth authenticates a node independently from administrator sessions.
func (s *NodeService) ReportHealth(ctx context.Context, id, secret string, healthy bool) (domain.Node, error) {
	if id == "" || secret == "" {
		return domain.Node{}, ErrNodeUnauthenticated
	}
	digest := sha256.Sum256([]byte(secret))
	node, err := s.nodes.SetNodeHealth(ctx, id, digest[:], healthy)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Node{}, ErrNodeUnauthenticated
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("report node health: %w", err)
	}
	return node, nil
}

// AssignHomeNode returns an existing assignment unchanged, or atomically picks
// the least-assigned eligible node and persists it for the user.
func (s *NodeService) AssignHomeNode(ctx context.Context, userID string) (domain.Node, error) {
	var assigned domain.Node
	err := s.nodes.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.HomeNodeID != "" {
			assigned, err = tx.GetNode(ctx, user.HomeNodeID)
			return err
		}
		assigned, err = tx.SelectNodeForAssignment(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNoNodeAvailable
		}
		if err != nil {
			return err
		}
		return tx.SetUserHomeNode(ctx, user.ID, assigned.ID)
	})
	if err != nil {
		return domain.Node{}, err
	}
	return assigned, nil
}

func validatedNode(input RegisterNodeInput) (domain.Node, error) {
	id := strings.TrimSpace(input.ID)
	smtp := strings.TrimSpace(input.SMTPHostname)
	imap := strings.TrimSpace(input.IMAPHostname)
	if id == "" || id != input.ID || len(id) > 128 {
		return domain.Node{}, fmt.Errorf("%w: node ID is invalid", ErrNodeInvalid)
	}
	for index := range id {
		character := id[index]
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || (index > 0 && (character == '-' || character == '_' || character == '.')) {
			continue
		}
		return domain.Node{}, fmt.Errorf("%w: node ID is invalid", ErrNodeInvalid)
	}
	if !validProtocolHostname(smtp) || !validProtocolHostname(imap) {
		return domain.Node{}, fmt.Errorf("%w: node hostnames are invalid", ErrNodeInvalid)
	}
	if input.MailboxCapacity <= 0 {
		return domain.Node{}, fmt.Errorf("%w: mailbox capacity must be positive", ErrNodeInvalid)
	}
	return domain.Node{
		ID: id, SMTPHostname: smtp, IMAPHostname: imap,
		MailboxCapacity:      input.MailboxCapacity,
		AcceptingAssignments: input.AcceptingAssignments,
	}, nil
}

func validProtocolHostname(hostname string) bool {
	if hostname == "" || len(hostname) > 253 {
		return false
	}
	for _, label := range strings.Split(hostname, ".") {
		if label == "" || len(label) > 63 || !asciiLetterOrDigit(label[0]) || !asciiLetterOrDigit(label[len(label)-1]) {
			return false
		}
		for index := 1; index < len(label)-1; index++ {
			if !asciiLetterOrDigit(label[index]) && label[index] != '-' {
				return false
			}
		}
	}
	return true
}

func asciiLetterOrDigit(character byte) bool {
	return (character >= 'a' && character <= 'z') ||
		(character >= 'A' && character <= 'Z') ||
		(character >= '0' && character <= '9')
}
