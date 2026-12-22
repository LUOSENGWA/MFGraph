// Package authz holds the authorization policies.
//
// Project ownership or host-admitted scope determines visibility.
// Only explicit grants can authorize privileged operations.
package authz

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

// ProjectOwner is the ports.Authorizer of standalone deployments.
type ProjectOwner struct{}

var _ ports.Authorizer = ProjectOwner{}

// Check implements ports.Authorizer.
func (ProjectOwner) Check(_ context.Context, p ports.Principal, action ports.Action, res ports.Resource) error {
	if p.Ref == "" {
		return ports.ErrNotFound
	}
	if action == ports.ActionProjectCreate && res.Type == ports.ResourceTenant {
		return allow(p, action)
	}
	if res.OwnerRef != "" && res.OwnerRef == p.Ref {
		return allow(p, action)
	}
	return ports.ErrNotFound
}

// ProjectScope enforces containment before checking capabilities.
type ProjectScope struct{}

var _ ports.Authorizer = ProjectScope{}

// Check implements ports.Authorizer.
func (ProjectScope) Check(_ context.Context, p ports.Principal, action ports.Action, res ports.Resource) error {
	if p.Ref == "" || p.ProjectScope == "" || res.Type == ports.ResourceTenant || res.ProjectID != p.ProjectScope {
		return ports.ErrNotFound
	}
	return allow(p, action)
}

func allow(p ports.Principal, action ports.Action) error {
	var need ports.Grant
	switch action {
	case ports.ActionWorkspaceRead, ports.ActionProjectRead:
		need = ports.Read
	case ports.ActionWorkspaceCreate, ports.ActionWorkspaceWrite, ports.ActionProjectCreate, ports.ActionProjectWrite:
		need = ports.Write
	case ports.ActionWorkspaceAdmin:
		need = ports.Admin
	default:
		return ports.ErrCapabilityDenied
	}
	return p.Grants.Check(true, need)
}
