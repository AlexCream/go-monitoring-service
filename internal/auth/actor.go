// Package auth identifica a quien hace la peticion: verifica los tokens de acceso que
// emite el servicio de identidad (sin consultarlo) y expone al usuario autenticado
// como Actor.
package auth

import (
	"slices"

	"github.com/google/uuid"
)

// Roles que emite el servicio de identidad. Es una lista cerrada que administra ese
// servicio; este interpreta que permite cada uno (COM-RN-03).
const (
	RoleAdministrator = "ADMINISTRATOR"
	RoleEditor        = "EDITOR"
	RolePublisher     = "PUBLISHER"
	RoleSupport       = "SUPPORT"
	RoleCertifier     = "CERTIFIER"
	RolePropietary    = "PROPIETARY"
	RoleTourist       = "TOURIST"
)

// Actor es el usuario autenticado de la peticion, tal como lo declara su token.
type Actor struct {
	UserID uuid.UUID
	Roles  []string
	// EmailVerified indica si el correo estaba verificado al emitirse el token.
	EmailVerified bool
}

// Has indica si el actor tiene alguno de los roles.
func (a Actor) Has(roles ...string) bool {
	for _, role := range roles {
		if slices.Contains(a.Roles, role) {
			return true
		}
	}

	return false
}

// IsStaff indica si el actor es personal interno (cualquier rol que no sea de viajero
// o propietario).
func (a Actor) IsStaff() bool {
	return a.Has(
		RoleAdministrator,
		RoleEditor,
		RolePublisher,
		RoleSupport,
		RoleCertifier,
	)
}
