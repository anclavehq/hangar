package client

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/anclavehq/hangar/internal/service/iam"
)

func (c *Client) CreateIAMUser(name string) (*iam.User, error) {
	return iamRequest[iam.User](c, "POST", "/admin/iam/users", map[string]string{"name": name})
}

func (c *Client) GetIAMUser(name string) (*iam.User, error) {
	return iamRequest[iam.User](c, "GET", iamPath("users", name), nil)
}

func (c *Client) ListIAMUsers() ([]iam.User, error) {
	list, err := iamRequest[struct {
		Users []iam.User `json:"users"`
	}](c, "GET", "/admin/iam/users", nil)
	if err != nil {
		return nil, err
	}
	return list.Users, nil
}

func (c *Client) DeleteIAMUser(name string) error {
	return c.iamNoContent("DELETE", iamPath("users", name))
}

func (c *Client) SetIAMUserEnabled(name string, enabled bool) (*iam.User, error) {
	action := "disable"
	if enabled {
		action = "enable"
	}
	return iamRequest[iam.User](c, "POST", iamPath("users", name, action), nil)
}

func (c *Client) AttachIAMUserPolicy(user, policyName string) (*iam.User, error) {
	return iamRequest[iam.User](c, "PUT", iamPath("users", user, "policies", policyName), nil)
}

func (c *Client) DetachIAMUserPolicy(user, policyName string) (*iam.User, error) {
	return iamRequest[iam.User](c, "DELETE", iamPath("users", user, "policies", policyName), nil)
}

func (c *Client) CreateIAMGroup(name string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "POST", "/admin/iam/groups", map[string]string{"name": name})
}

func (c *Client) GetIAMGroup(name string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "GET", iamPath("groups", name), nil)
}

func (c *Client) ListIAMGroups() ([]iam.Group, error) {
	list, err := iamRequest[struct {
		Groups []iam.Group `json:"groups"`
	}](c, "GET", "/admin/iam/groups", nil)
	if err != nil {
		return nil, err
	}
	return list.Groups, nil
}

func (c *Client) DeleteIAMGroup(name string) error {
	return c.iamNoContent("DELETE", iamPath("groups", name))
}

func (c *Client) AddIAMGroupMember(group, user string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "PUT", iamPath("groups", group, "members", user), nil)
}

func (c *Client) RemoveIAMGroupMember(group, user string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "DELETE", iamPath("groups", group, "members", user), nil)
}

func (c *Client) AttachIAMGroupPolicy(group, policyName string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "PUT", iamPath("groups", group, "policies", policyName), nil)
}

func (c *Client) DetachIAMGroupPolicy(group, policyName string) (*iam.Group, error) {
	return iamRequest[iam.Group](c, "DELETE", iamPath("groups", group, "policies", policyName), nil)
}

func (c *Client) CreateIAMPolicy(name string, document []byte) (*iam.Policy, error) {
	body := struct {
		Name     string          `json:"name"`
		Document json.RawMessage `json:"document"`
	}{Name: name, Document: document}
	return iamRequest[iam.Policy](c, "POST", "/admin/iam/policies", body)
}

func (c *Client) UpdateIAMPolicy(name string, document []byte) (*iam.Policy, error) {
	body := struct {
		Document json.RawMessage `json:"document"`
	}{Document: document}
	return iamRequest[iam.Policy](c, "PUT", iamPath("policies", name), body)
}

func (c *Client) GetIAMPolicy(name string) (*iam.Policy, error) {
	return iamRequest[iam.Policy](c, "GET", iamPath("policies", name), nil)
}

func (c *Client) ListIAMPolicies() ([]iam.Policy, error) {
	list, err := iamRequest[struct {
		Policies []iam.Policy `json:"policies"`
	}](c, "GET", "/admin/iam/policies", nil)
	if err != nil {
		return nil, err
	}
	return list.Policies, nil
}

func (c *Client) DeleteIAMPolicy(name string) error {
	return c.iamNoContent("DELETE", iamPath("policies", name))
}

func (c *Client) CreateIAMRole(name string, maxSessionSeconds int) (*iam.Role, error) {
	body := struct {
		Name              string `json:"name"`
		MaxSessionSeconds int    `json:"max_session_seconds,omitempty"`
	}{Name: name, MaxSessionSeconds: maxSessionSeconds}
	return iamRequest[iam.Role](c, "POST", "/admin/iam/roles", body)
}

func (c *Client) GetIAMRole(name string) (*iam.Role, error) {
	return iamRequest[iam.Role](c, "GET", iamPath("roles", name), nil)
}

func (c *Client) ListIAMRoles() ([]iam.Role, error) {
	list, err := iamRequest[struct {
		Roles []iam.Role `json:"roles"`
	}](c, "GET", "/admin/iam/roles", nil)
	if err != nil {
		return nil, err
	}
	return list.Roles, nil
}

func (c *Client) DeleteIAMRole(name string) error {
	return c.iamNoContent("DELETE", iamPath("roles", name))
}

func (c *Client) AttachIAMRolePolicy(role, policyName string) (*iam.Role, error) {
	return iamRequest[iam.Role](c, "PUT", iamPath("roles", role, "policies", policyName), nil)
}

func (c *Client) DetachIAMRolePolicy(role, policyName string) (*iam.Role, error) {
	return iamRequest[iam.Role](c, "DELETE", iamPath("roles", role, "policies", policyName), nil)
}

func (c *Client) SetIAMRoleTrust(role string, trust []iam.TrustEntry) (*iam.Role, error) {
	body := struct {
		Trust []iam.TrustEntry `json:"trust"`
	}{Trust: trust}
	return iamRequest[iam.Role](c, "PUT", iamPath("roles", role, "trust"), body)
}

func (c *Client) ListIAMSessions() ([]iam.SessionInfo, error) {
	list, err := iamRequest[struct {
		Sessions []iam.SessionInfo `json:"sessions"`
	}](c, "GET", "/admin/iam/sessions", nil)
	if err != nil {
		return nil, err
	}
	return list.Sessions, nil
}

func (c *Client) RevokeIAMSession(accessKeyID string) error {
	return c.iamNoContent("DELETE", iamPath("sessions", accessKeyID))
}

func iamPath(segments ...string) string {
	path := "/admin/iam"
	for _, s := range segments {
		path += "/" + url.PathEscape(s)
	}
	return path
}

func (c *Client) iamNoContent(method, path string) error {
	resp, err := c.doRequest(method, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func iamRequest[T any](c *Client, method, path string, body any) (*T, error) {
	resp, err := c.doRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	return &out, nil
}
