package handlers

// Lookups for records that a request refers to by id, name or email. Each one
// only finds records in the caller's organization, so a request cannot link a
// task or project to another organization's data.

import (
	"context"
	"errors"
	"net/http"

	"coffee-desk-demo/database"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// resolveOrgProject returns the ID of the project in orgID that ref names,
// either by its UUID or by its name. It returns errNotFound for a project
// that does not exist or belongs to another organization.
func resolveOrgProject(orgID, ref string) (uuid.UUID, error) {
	query := database.DB.Where("organization_id = ?", orgID)
	if id, err := uuid.Parse(ref); err == nil {
		query = query.Where("id = ?", id)
	} else {
		query = query.Where("name = ?", ref)
	}

	var project database.Project
	if err := query.First(&project).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return uuid.Nil, errNotFound
		}
		return uuid.Nil, err
	}
	return project.ID, nil
}

// resolveOrgUser returns the local ID of the user that ref names, either by
// their local UUID or by their email, if they are a member of orgID. The local
// users table is shared by all organizations, so membership is checked in
// Scalekit. It returns errNotFound for anyone outside the organization.
func resolveOrgUser(ctx context.Context, orgID, ref string) (uuid.UUID, error) {
	query := database.DB
	if id, err := uuid.Parse(ref); err == nil {
		query = query.Where("id = ?", id)
	} else {
		query = query.Where("email = ?", ref)
	}

	var user database.User
	if err := query.First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return uuid.Nil, errNotFound
		}
		return uuid.Nil, err
	}

	client, err := GetScaleKitClient()
	if err != nil {
		return uuid.Nil, err
	}
	isMember, err := isOrgMember(ctx, client, orgID, user.ExternalID)
	if err != nil {
		return uuid.Nil, err
	}
	if !isMember {
		return uuid.Nil, errNotFound
	}
	return user.ID, nil
}

// writeLookupError answers a request whose project or user reference failed
// to resolve: 400 when it is not in the organization, 500 otherwise.
func writeLookupError(c *gin.Context, what string, err error) {
	if errors.Is(err, errNotFound) {
		c.JSON(http.StatusBadRequest, gin.H{"error": what + " not found"})
		return
	}
	handleInternalError(c, err)
}
