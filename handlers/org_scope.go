package handlers

// Lookups for records that a request refers to by id, name or email. Each one
// only finds records in the caller's organization, so a request cannot link a
// task or project to another organization's data.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"coffee-desk-demo/database"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/scalekit-inc/scalekit-sdk-go/v2"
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
			log.Printf("resolveOrgProject: ref=%q not found in org=%s", ref, orgID)
			return uuid.Nil, errNotFound
		}
		return uuid.Nil, fmt.Errorf("resolve project %q in org %s: %w", ref, orgID, err)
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
			log.Printf("resolveOrgUser: ref=%q has no local user", ref)
			return uuid.Nil, errNotFound
		}
		return uuid.Nil, fmt.Errorf("resolve user %q in org %s: %w", ref, orgID, err)
	}

	client, err := GetScaleKitClient()
	if err != nil {
		return uuid.Nil, err
	}
	var isMember bool
	if strings.HasPrefix(user.ExternalID, "usr_") {
		isMember, err = isOrgMember(ctx, client, orgID, user.ExternalID)
	} else {
		// Rows written by the directory-sync webhook (handleUserCreated) hold the
		// directory user id, not a Scalekit user id: match on email instead.
		isMember, err = isOrgMemberByEmail(ctx, client, orgID, user.Email)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("resolve user %q in org %s: %w", ref, orgID, err)
	}
	if !isMember {
		log.Printf("resolveOrgUser: ref=%q (user %s) is not a member of org=%s", ref, user.ExternalID, orgID)
		return uuid.Nil, errNotFound
	}
	return user.ID, nil
}

// isOrgMemberByEmail reports whether orgID has a member with this email.
func isOrgMemberByEmail(ctx context.Context, client scalekit.Scalekit, orgID, email string) (bool, error) {
	options := &scalekit.ListUsersOptions{PageSize: 100}
	for {
		page, err := client.User().ListOrganizationUsers(ctx, orgID, options)
		if err != nil {
			return false, err
		}
		for _, user := range page.GetUsers() {
			if strings.EqualFold(user.GetEmail(), email) {
				return true, nil
			}
		}
		if page.GetNextPageToken() == "" {
			return false, nil
		}
		options.PageToken = page.GetNextPageToken()
	}
}

// writeLookupError answers a request whose project or user reference failed
// to resolve: 400 when it is not in the organization, 500 otherwise.
func writeLookupError(c *gin.Context, what string, err error) {
	if errors.Is(err, errNotFound) {
		log.Printf("%s %s: %s not found in the caller's org", c.Request.Method, c.FullPath(), what)
		c.JSON(http.StatusBadRequest, gin.H{"error": what + " not found"})
		return
	}
	handleInternalError(c, err)
}
