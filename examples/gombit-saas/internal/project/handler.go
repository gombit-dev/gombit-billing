package project

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/contract"
	"github.com/gombit-dev/gombit/database"
	"github.com/gombit-dev/gombit/framework"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/plans"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

// Handler serves the projects of the signed-in user.
type Handler struct {
	App     *framework.App
	Billing *gombit.Billing
}

type projectData struct {
	ID        uint      `json:"id" example:"1"`
	Name      string    `json:"name" example:"Website"`
	CreatedAt time.Time `json:"created_at"`
}

type listProjectsInput struct {
	Page    int `query:"page" doc:"1-based page"`
	PerPage int `query:"per_page" doc:"Page size"`
}

type listProjectsOutput struct {
	Body contract.DataMeta[[]projectData, contract.PageMeta]
}

type createProjectInput struct {
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"120" example:"Website"`
	}
}

type projectOutput struct {
	Body contract.Data[projectData]
}

type projectInput struct {
	ID string `path:"id" doc:"Project identifier"`
}

type exportOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

// owned limits a query to what belongs to the signed-in user.
func (h *Handler) owned(ctx context.Context) (*gorm.DB, auth.User, error) {
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, user, contract.WithContext(ctx, contract.Authentication("sign in first"))
	}
	return h.App.DB().WithContext(ctx).Model(&Project{}).Where("owner_id = ?", user.ID), user, nil
}

func (h *Handler) list(ctx context.Context, input *listProjectsInput) (*listProjectsOutput, error) {
	projects, _, err := h.owned(ctx)
	if err != nil {
		return nil, err
	}
	page, perPage := contract.ClampPage(input.Page, input.PerPage)
	var total int64
	var rows []Project
	if err := errors.Join(
		projects.Session(&gorm.Session{}).Count(&total).Error,
		projects.Session(&gorm.Session{}).Order("id").Offset(contract.PageOffset(page, perPage)).Limit(perPage).Find(&rows).Error,
	); err != nil {
		return nil, contract.WithContext(ctx, contract.Internal("list projects"))
	}
	items := make([]projectData, len(rows))
	for i, row := range rows {
		items[i] = toData(row)
	}
	return &listProjectsOutput{Body: contract.DataMeta[[]projectData, contract.PageMeta]{
		Data: items, Meta: &contract.PageMeta{Page: page, PerPage: perPage, Total: total},
	}}, nil
}

// create counts first, and takes it back if the plan does not allow that many. The
// database makes the user's next request wait at that row until this one is done.
func (h *Handler) create(ctx context.Context, input *createProjectInput) (*projectOutput, error) {
	_, user, err := h.owned(ctx)
	if err != nil {
		return nil, err
	}
	row := Project{OwnerID: user.ID, Name: input.Body.Name}
	err = h.App.Tx(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "owner_id"}},
			DoUpdates: clause.Assignments(map[string]any{"projects": gorm.Expr("project_usage.projects + 1")}),
		}).Create(&Usage{OwnerID: user.ID, Projects: 1}).Error; err != nil {
			return err
		}
		var used Usage
		if err := tx.Take(&used, user.ID).Error; err != nil {
			return err
		}
		now, err := h.Billing.EntitlementsTx(tx, gombit.UserSubject(user))
		if err != nil {
			return gombit.Error(ctx, err)
		}
		if limit, ok := now.Limit(plans.Projects); !ok || used.Projects > limit {
			refusal := contract.Authorization(fmt.Sprintf("the %s plan allows %d projects", now.Plan, limit))
			refusal.Body.Code = gombit.CodePlanRequired
			return contract.WithContext(ctx, refusal)
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		return nil, failure(ctx, err, "create project")
	}
	return &projectOutput{Body: contract.Data[projectData]{Data: toData(row)}}, nil
}

func (h *Handler) delete(ctx context.Context, input *projectInput) (*struct{}, error) {
	_, user, err := h.owned(ctx)
	if err != nil {
		return nil, err
	}
	notFound := contract.WithContext(ctx, contract.NotFound("project not found"))
	id, err := strconv.ParseUint(input.ID, 10, 63)
	if err != nil {
		return nil, notFound
	}
	err = h.App.Tx(ctx, func(tx *gorm.DB) error {
		// In the same order as create, so that they cannot wait for each other.
		if err := tx.Model(&Usage{}).Where("owner_id = ?", user.ID).
			Update("projects", gorm.Expr("projects - 1")).Error; err != nil {
			return err
		}
		deleted := tx.Where("owner_id = ?", user.ID).Delete(&Project{}, uint(id))
		if deleted.Error == nil && deleted.RowsAffected == 0 {
			return notFound
		}
		return deleted.Error
	})
	if err != nil {
		return nil, failure(ctx, err, "delete project")
	}
	return nil, nil
}

// export needs the paid feature, and returns the user's own projects only. One does not
// replace the other.
func (h *Handler) export(ctx context.Context, _ *struct{}) (*exportOutput, error) {
	projects, user, err := h.owned(ctx)
	if err != nil {
		return nil, err
	}
	now, err := h.Billing.Entitlements(ctx, gombit.UserSubject(user))
	if err == nil {
		err = now.RequireFeature(plans.Export)
	}
	if err != nil {
		return nil, gombit.Error(ctx, err)
	}
	var rows []Project
	if err := projects.Order("id").Find(&rows).Error; err != nil {
		return nil, contract.WithContext(ctx, contract.Internal("export projects"))
	}
	var file bytes.Buffer
	w := csv.NewWriter(&file)
	_ = w.Write([]string{"id", "name", "created_at"})
	for _, row := range rows {
		_ = w.Write([]string{strconv.FormatUint(uint64(row.ID), 10), cell(row.Name), row.CreatedAt.UTC().Format(time.RFC3339)})
	}
	w.Flush()
	return &exportOutput{
		ContentType: "text/csv; charset=utf-8", ContentDisposition: `attachment; filename="projects.csv"`, Body: file.Bytes(),
	}, nil
}

// cell keeps a spreadsheet from running a name as a formula.
func cell(text string) string {
	if strings.ContainsAny(text[:min(1, len(text))], "=+-@\t\r") {
		return "'" + text
	}
	return text
}

// failure keeps the answers that a transaction returned, and hides everything else.
func failure(ctx context.Context, err error, operation string) error {
	var answer *contract.ErrorEnvelope
	if errors.As(err, &answer) {
		return err
	}
	return database.MapPersistError(ctx, err, "resource already exists", operation)
}

func toData(row Project) projectData {
	return projectData{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt}
}
