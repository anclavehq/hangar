package admin

import (
	"encoding/json"
	"net/url"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/iam"
)

type createNamedRequest struct {
	Name string `json:"name"`
}

type createPolicyRequest struct {
	Name     string          `json:"name"`
	Document json.RawMessage `json:"document"`
}

type updatePolicyRequest struct {
	Document json.RawMessage `json:"document"`
}

func decodeBody(c *fiber.Ctx, into any) error {
	if err := json.Unmarshal(c.Body(), into); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}
	return nil
}

// pathParam decodes the escapes a client may put in a name: "," is escaped in a path segment and
// the router leaves it as is. A decoded name never holds a "%", which no valid name contains.
func pathParam(c *fiber.Ctx, name string) string {
	raw := c.Params(name)
	if decoded, err := url.PathUnescape(raw); err == nil {
		return decoded
	}
	return raw
}

func CreateIAMUser(c *fiber.Ctx) error {
	var req createNamedRequest
	if err := decodeBody(c, &req); err != nil {
		return err
	}

	user, err := iam.CreateUser(req.Name)
	recordAdmin(c, "iam.user.create", "iam_user", req.Name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, user)
}

func ListIAMUsers(c *fiber.Ctx) error {
	users, err := iam.ListUsers()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"users": users, "count": len(users)})
}

func GetIAMUser(c *fiber.Ctx) error {
	user, err := iam.GetUser(pathParam(c, "name"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, user)
}

func DeleteIAMUser(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	err := iam.DeleteUser(name)
	recordAdmin(c, "iam.user.delete", "iam_user", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func EnableIAMUser(c *fiber.Ctx) error {
	return setIAMUserDisabled(c, false, "iam.user.enable")
}

func DisableIAMUser(c *fiber.Ctx) error {
	return setIAMUserDisabled(c, true, "iam.user.disable")
}

func setIAMUserDisabled(c *fiber.Ctx, disabled bool, action string) error {
	name := pathParam(c, "name")

	user, err := iam.SetUserDisabled(name, disabled)
	recordAdmin(c, action, "iam_user", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, user)
}

func AttachIAMUserPolicy(c *fiber.Ctx) error {
	return changeIAMUserPolicy(c, iam.AttachUserPolicy, "iam.user.policy.attach")
}

func DetachIAMUserPolicy(c *fiber.Ctx) error {
	return changeIAMUserPolicy(c, iam.DetachUserPolicy, "iam.user.policy.detach")
}

func changeIAMUserPolicy(c *fiber.Ctx, change func(user, policy string) (*iam.User, error), action string) error {
	name, policyName := pathParam(c, "name"), pathParam(c, "policy")

	user, err := change(name, policyName)
	recordAdmin(c, action, "iam_user", name+"/"+policyName, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, user)
}

func CreateIAMGroup(c *fiber.Ctx) error {
	var req createNamedRequest
	if err := decodeBody(c, &req); err != nil {
		return err
	}

	group, err := iam.CreateGroup(req.Name)
	recordAdmin(c, "iam.group.create", "iam_group", req.Name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, group)
}

func ListIAMGroups(c *fiber.Ctx) error {
	groups, err := iam.ListGroups()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"groups": groups, "count": len(groups)})
}

func GetIAMGroup(c *fiber.Ctx) error {
	group, err := iam.GetGroup(pathParam(c, "name"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, group)
}

func DeleteIAMGroup(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	err := iam.DeleteGroup(name)
	recordAdmin(c, "iam.group.delete", "iam_group", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func AddIAMGroupMember(c *fiber.Ctx) error {
	return changeIAMGroup(c, iam.AddGroupMember, "user", "iam.group.member.add")
}

func RemoveIAMGroupMember(c *fiber.Ctx) error {
	return changeIAMGroup(c, iam.RemoveGroupMember, "user", "iam.group.member.remove")
}

func AttachIAMGroupPolicy(c *fiber.Ctx) error {
	return changeIAMGroup(c, iam.AttachGroupPolicy, "policy", "iam.group.policy.attach")
}

func DetachIAMGroupPolicy(c *fiber.Ctx) error {
	return changeIAMGroup(c, iam.DetachGroupPolicy, "policy", "iam.group.policy.detach")
}

func changeIAMGroup(c *fiber.Ctx, change func(group, subject string) (*iam.Group, error), param, action string) error {
	name, subject := pathParam(c, "name"), pathParam(c, param)

	group, err := change(name, subject)
	recordAdmin(c, action, "iam_group", name+"/"+subject, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, group)
}

func CreateIAMPolicy(c *fiber.Ctx) error {
	var req createPolicyRequest
	if err := decodeBody(c, &req); err != nil {
		return err
	}

	created, err := iam.CreatePolicy(req.Name, req.Document)
	recordAdmin(c, "iam.policy.create", "iam_policy", req.Name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, created)
}

func UpdateIAMPolicy(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	var req updatePolicyRequest
	if err := decodeBody(c, &req); err != nil {
		return err
	}

	updated, err := iam.UpdatePolicy(name, req.Document)
	recordAdmin(c, "iam.policy.update", "iam_policy", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, updated)
}

func ListIAMPolicies(c *fiber.Ctx) error {
	policies, err := iam.ListPolicies()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"policies": policies, "count": len(policies)})
}

func GetIAMPolicy(c *fiber.Ctx) error {
	found, err := iam.GetPolicy(pathParam(c, "name"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, found)
}

func DeleteIAMPolicy(c *fiber.Ctx) error {
	name := pathParam(c, "name")

	err := iam.DeletePolicy(name)
	recordAdmin(c, "iam.policy.delete", "iam_policy", name, err)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
