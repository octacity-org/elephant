// Package storage defines the atomic persistence boundary consumed by the app.
package storage

import (
	"context"

	"elephant/internal/model"
)

// MaxIncoming bounds how many incoming edges Tx.Incoming returns for one node.
// It is a safety cap far above normal use; callers report truncation.
const MaxIncoming = 10000

// Store serializes a complete operation in a transaction, including graph edits.
type Store interface {
	Transact(context.Context, func(Tx) error) error
	Backup(string) error
}
type Tx interface {
	Identity() (string, error)
	EnsureSource(model.Project, string) (model.Project, error)
	Source(string, string) (model.Project, error)
	Message(string, string, string) (bool, error)
	Remotes() ([]model.Remote, error)
	SaveRemote(model.Remote) error
	RemoveRemote(string) error

	Project(string) (model.Project, error)
	CreateProject(model.Project) error
	Get(model.Project, string) (model.Entry, error)
	Put(model.Project, model.Entry) error
	List(model.Project, model.Filter) ([]model.Entry, error)
	Link(model.Project, model.Relation) error
	Unlink(model.Relation) error
	Relations(string) ([]model.Relation, error)

	Sources() ([]model.Project, error)
	RecordAdoption(model.Adoption) error
	Adoption(projectIdentity, sourceElephantID, sourceEntryID string) (model.Adoption, error)
	AdoptionsBySource(projectIdentity, sourceElephantID string) ([]model.Adoption, error)
	// Archived adoption receipts belong to one imported archive table. They
	// stay outside the live registry so an import can never satisfy, shadow,
	// or alter a local adoption.
	RecordArchivedAdoption(archiveTable string, a model.Adoption) error
	ArchivedAdoptions(archiveTable string) ([]model.Adoption, error)
	PutEvidence(model.Project, model.Evidence) error
	Evidence(model.Project, string) ([]model.Evidence, error)
	EvidenceByID(model.Project, string) (model.Evidence, error)
	DeleteEvidence(model.Project, string) error
	PutCheckpoint(model.Project, model.Checkpoint) error
	GetCheckpoint(model.Project, string) (model.Checkpoint, error)
	ListCheckpoints(model.Project, int, int) ([]model.Checkpoint, error)
	Search(model.Project, model.SearchQuery) ([]model.Entry, error)
	// SearchCheckpoints returns the checkpoints matching a text query, best
	// first and at most limit.
	SearchCheckpoints(p model.Project, query string, limit int) ([]model.CheckpointMatch, error)
	// Similar returns the unreplaced entries whose text most resembles that of
	// a stored entry, most similar first and at most limit.
	Similar(p model.Project, e model.Entry, limit int) ([]model.Entry, error)
	// Incoming lists edges pointing at a node, oldest first, and reports
	// whether more than MaxIncoming edges exist.
	Incoming(string) ([]model.Relation, bool, error)
}
