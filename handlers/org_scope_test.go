package handlers

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"coffee-desk-demo/database"
)

type orgFixture struct {
	projectA, projectB database.Project
	userA, userB       database.User
	taskA              database.Task
}

// seedOrgs creates a project and a user in each of orgA and orgB, and a task in orgA.
func seedOrgs(t *testing.T) orgFixture {
	t.Helper()
	f := orgFixture{
		projectA: database.Project{OrganizationID: orgA, Name: "Alpha", Priority: "P1", Status: "Todo"},
		projectB: database.Project{OrganizationID: orgB, Name: "Beta", Priority: "P1", Status: "Todo"},
		userA:    database.User{ExternalID: "usr_member", Email: "member@a.example.com"},
		userB:    database.User{ExternalID: "usr_other", Email: "other@b.example.com"},
	}
	for _, record := range []interface{}{&f.projectA, &f.projectB, &f.userA, &f.userB} {
		if err := database.DB.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	f.taskA = database.Task{OrganizationID: orgA, Name: "Task", Priority: "P1", Status: "Todo"}
	if err := database.DB.Create(&f.taskA).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

func TestResolveOrgProject(t *testing.T) {
	useFakeScalekit(t)
	useTestDB(t)
	f := seedOrgs(t)

	for _, ref := range []string{f.projectA.ID.String(), "Alpha"} {
		if id, err := resolveOrgProject(orgA, ref); err != nil || id != f.projectA.ID {
			t.Errorf("own project %q: id=%v err=%v", ref, id, err)
		}
	}
	for _, ref := range []string{f.projectB.ID.String(), "Beta", "Nope"} {
		if _, err := resolveOrgProject(orgA, ref); !errors.Is(err, errNotFound) {
			t.Errorf("other org's project %q: err = %v, want errNotFound", ref, err)
		}
	}
}

func TestResolveOrgUser(t *testing.T) {
	useFakeScalekit(t)
	useTestDB(t)
	f := seedOrgs(t)
	ctx := context.Background()

	for _, ref := range []string{f.userA.ID.String(), f.userA.Email} {
		if id, err := resolveOrgUser(ctx, orgA, ref); err != nil || id != f.userA.ID {
			t.Errorf("own member %q: id=%v err=%v", ref, id, err)
		}
	}
	for _, ref := range []string{f.userB.ID.String(), f.userB.Email, "nobody@example.com"} {
		if _, err := resolveOrgUser(ctx, orgA, ref); !errors.Is(err, errNotFound) {
			t.Errorf("other org's user %q: err = %v, want errNotFound", ref, err)
		}
	}
}

func TestTaskAndProjectHandlersStayInOrg(t *testing.T) {
	useFakeScalekit(t)
	useTestDB(t)
	f := seedOrgs(t)
	token := accessToken(t, "usr_member", orgA)
	taskPath := "/api/tasks/" + f.taskA.ID.String()

	check := func(name string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: status = %d, want %d", name, got, want)
		}
	}

	otherProject := f.projectB.ID.String()
	check("create task in another org's project",
		request(CreateTaskHandler, "POST", "/api/tasks", "/api/tasks", token,
			`{"name":"x","priority":"P1","status":"Todo","project_id":"`+otherProject+`"}`).Code, http.StatusBadRequest)
	check("create task assigned to another org's user",
		request(CreateTaskHandler, "POST", "/api/tasks", "/api/tasks", token,
			`{"name":"x","priority":"P1","status":"Todo","assignee_id":"`+f.userB.Email+`"}`).Code, http.StatusBadRequest)
	check("move task to another org's project",
		request(UpdateTaskHandler, "PUT", taskPath, "/api/tasks/:id", token,
			`{"project_id":"`+otherProject+`"}`).Code, http.StatusBadRequest)
	check("assign task to another org's user by id",
		request(UpdateTaskHandler, "PUT", taskPath, "/api/tasks/:id", token,
			`{"assignee_id":"`+f.userB.ID.String()+`"}`).Code, http.StatusBadRequest)
	check("create project owned by another org's user",
		request(CreateProjectHandler, "POST", "/api/projects", "/api/projects", token,
			`{"name":"x","priority":"P1","status":"Todo","owner_id":"`+f.userB.ID.String()+`"}`).Code, http.StatusBadRequest)
	check("give project to another org's user",
		request(UpdateProjectHandler, "PUT", "/api/projects/"+f.projectA.ID.String(), "/api/projects/:id", token,
			`{"owner_id":"`+f.userB.Email+`"}`).Code, http.StatusBadRequest)

	// The same requests inside the org work.
	check("create task in own project",
		request(CreateTaskHandler, "POST", "/api/tasks", "/api/tasks", token,
			`{"name":"x","priority":"P1","status":"Todo","project_id":"Alpha","assignee_id":"`+f.userA.Email+`"}`).Code, http.StatusCreated)
	check("update task in own org",
		request(UpdateTaskHandler, "PUT", taskPath, "/api/tasks/:id", token,
			`{"project_id":"`+f.projectA.ID.String()+`","assignee_id":"`+f.userA.ID.String()+`"}`).Code, http.StatusOK)
	check("update project in own org",
		request(UpdateProjectHandler, "PUT", "/api/projects/"+f.projectA.ID.String(), "/api/projects/:id", token,
			`{"owner_id":"`+f.userA.Email+`"}`).Code, http.StatusOK)

	// A task in another org can't be read or changed at all.
	check("update another org's task",
		request(UpdateTaskHandler, "PUT", taskPath, "/api/tasks/:id", accessToken(t, "usr_other", orgB), `{"name":"y"}`).Code,
		http.StatusNotFound)
}

func TestGetTasksFilters(t *testing.T) {
	useFakeScalekit(t)
	useTestDB(t)
	f := seedOrgs(t)
	token := accessToken(t, "usr_member", orgA)

	for query, want := range map[string]int{
		"assignee_id=not-a-uuid":               http.StatusBadRequest,
		"assignee_id=1'%20OR%20'1'='1":         http.StatusBadRequest,
		"project_id=not-a-uuid":                http.StatusBadRequest,
		"status=Deleted":                       http.StatusBadRequest,
		"":                                     http.StatusOK,
		"status=Todo":                          http.StatusOK,
		"project_id=" + f.projectA.ID.String(): http.StatusOK,
		"assignee_id=" + f.userA.ID.String():   http.StatusOK,
	} {
		w := request(GetTasksHandler, "GET", "/api/tasks?"+query, "/api/tasks", token, "")
		if w.Code != want {
			t.Errorf("?%s: status = %d, want %d: %s", query, w.Code, want, w.Body)
		}
	}
}

func TestDeleteMemberLocalRow(t *testing.T) {
	route := "/api/workspace/members/:member_id"

	t.Run("kept while the user is in another org", func(t *testing.T) {
		useFakeScalekit(t)
		useTestDB(t)
		database.DB.Create(&database.User{ExternalID: "usr_both", Email: "both@example.com"})
		request(DeleteWorkspaceMemberHandler, "DELETE", "/api/workspace/members/usr_both", route, accessToken(t, "usr_admin", orgA), "")
		var n int64
		database.DB.Model(&database.User{}).Where("external_id = ?", "usr_both").Count(&n)
		if n != 1 {
			t.Fatal("local row deleted for a user who still exists in Scalekit")
		}
	})

	t.Run("deleted once the user is gone from Scalekit", func(t *testing.T) {
		useFakeScalekit(t)
		useTestDB(t)
		database.DB.Create(&database.User{ExternalID: "usr_member", Email: "member@example.com"})
		w := request(DeleteWorkspaceMemberHandler, "DELETE", "/api/workspace/members/usr_member", route, accessToken(t, "usr_admin", orgA), "")
		var n int64
		database.DB.Model(&database.User{}).Where("external_id = ?", "usr_member").Count(&n)
		if w.Code != http.StatusOK || n != 0 {
			t.Fatalf("status = %d, local rows = %d", w.Code, n)
		}
	})
}

func TestResolveOrgUserWithoutScalekitID(t *testing.T) {
	useFakeScalekit(t)
	useTestDB(t)
	// Users synced by SCIM have the directory's id, not a usr_ id: they are
	// checked against the org's member list by email.
	scim := database.User{ExternalID: "dirusr_42", Email: "USR_BOTH@example.com"}
	stranger := database.User{ExternalID: "dirusr_43", Email: "usr_other@example.com"}
	for _, u := range []*database.User{&scim, &stranger} {
		if err := database.DB.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if id, err := resolveOrgUser(ctx, orgA, scim.ID.String()); err != nil || id != scim.ID {
		t.Errorf("SCIM member of orgA: id=%v err=%v", id, err)
	}
	if _, err := resolveOrgUser(ctx, orgA, stranger.ID.String()); !errors.Is(err, errNotFound) {
		t.Errorf("SCIM user of orgB only: err = %v, want errNotFound", err)
	}
}

func TestUpdateKeepsAssigneeWhoLeftOrg(t *testing.T) {
	fake := useFakeScalekit(t)
	useTestDB(t)
	f := seedOrgs(t)

	task := database.Task{OrganizationID: orgA, Name: "Old", Priority: "P1", Status: "Todo", AssigneeID: &f.userA.ID}
	if err := database.DB.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	f.projectA.OwnerID = &f.userA.ID
	if err := database.DB.Save(&f.projectA).Error; err != nil {
		t.Fatal(err)
	}
	// The assignee leaves orgA. Editing other fields, with the form sending
	// the unchanged assignee back, must still work.
	delete(fake.users, "usr_member")
	token := accessToken(t, "usr_admin", orgA)

	w := request(UpdateTaskHandler, "PUT", "/api/tasks/"+task.ID.String(), "/api/tasks/:id", token,
		`{"name":"Renamed","assignee_id":"`+f.userA.ID.String()+`"}`)
	if w.Code != http.StatusOK {
		t.Errorf("task update with unchanged assignee: status = %d, want 200: %s", w.Code, w.Body)
	}
	w = request(UpdateProjectHandler, "PUT", "/api/projects/"+f.projectA.ID.String(), "/api/projects/:id", token,
		`{"name":"Renamed","owner_id":"`+f.userA.ID.String()+`"}`)
	if w.Code != http.StatusOK {
		t.Errorf("project update with unchanged owner: status = %d, want 200: %s", w.Code, w.Body)
	}
	// Assigning them anew is still refused.
	w = request(UpdateTaskHandler, "PUT", "/api/tasks/"+f.taskA.ID.String(), "/api/tasks/:id", token,
		`{"assignee_id":"`+f.userA.ID.String()+`"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("assigning a former member: status = %d, want 400", w.Code)
	}
}
