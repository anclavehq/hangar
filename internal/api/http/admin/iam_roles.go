package admin

import (
	"bytes"
	"encoding/json"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/iam"
)

type createRoleRequest struct {
	Name              string `json:"name"`
	MaxSessionSeconds int    `json:"max_session_seconds"`
}

type setRoleTrustRequest struct {
	Trust []iam.TrustEntry `json:"trust"`
}

func CreateIAMRole(c *fiber.Ctx) error {
	var req createRoleRequest
	if err := decodeBody(c, &req); err != nil {
		return err
	}

	role, err := iam.CreateRole(req.Name, req.MaxSessionSeconds)
	recordAdmin(c, "iam.role.create", "iam_role", req.Name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, role)
}

func ListIAMRoles(c *fiber.Ctx) error {
	roles, err := iam.ListRoles()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"roles": roles, "count": len(roles)})
}

func GetIAMRole(c *fiber.Ctx) error {
	role, err := iam.GetRole(pathParam(c, "name"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, role)
}

func DeleteIAMRole(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	err := iam.DeleteRole(name)
	recordAdmin(c, "iam.role.delete", "iam_role", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func AttachIAMRolePolicy(c *fiber.Ctx) error {
	return changeIAMRolePolicy(c, iam.AttachRolePolicy, "iam.role.policy.attach")
}

func DetachIAMRolePolicy(c *fiber.Ctx) error {
	return changeIAMRolePolicy(c, iam.DetachRolePolicy, "iam.role.policy.detach")
}

func changeIAMRolePolicy(c *fiber.Ctx, change func(role, policy string) (*iam.Role, error), action string) error {
	name, policyName := pathParam(c, "name"), pathParam(c, "policy")

	role, err := change(name, policyName)
	recordAdmin(c, action, "iam_role", name+"/"+policyName, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, role)
}

func SetIAMRoleTrust(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	var req setRoleTrustRequest
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}

	role, err := iam.SetRoleTrust(name, req.Trust)
	recordAdmin(c, "iam.role.trust.set", "iam_role", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, role)
}

func ListIAMSessions(c *fiber.Ctx) error {
	sessions, err := iam.ListSessions()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"sessions": sessions, "count": len(sessions)})
}

func RevokeIAMSession(c *fiber.Ctx) error {
	id := pathParam(c, "id")

	err := iam.RevokeSession(id)
	recordAdmin(c, "iam.session.revoke", "iam_session", id, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
