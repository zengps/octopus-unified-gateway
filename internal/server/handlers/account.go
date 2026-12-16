package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/account").Use(middleware.Auth()).Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/list", http.MethodGet).Handle(listAccounts)).
		AddRoute(router.NewRoute("/create", http.MethodPost).Handle(createAccount)).
		AddRoute(router.NewRoute("/update", http.MethodPost).Handle(updateAccount)).
		AddRoute(router.NewRoute("/delete/:id", http.MethodDelete).Handle(deleteAccount))
}
func listAccounts(c *gin.Context) { resp.Success(c, op.AccountList()) }
func createAccount(c *gin.Context) {
	var account model.Account
	if err := c.ShouldBindJSON(&account); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccountCreate(&account, c.Request.Context()); err != nil {
		accountError(c, err)
		return
	}
	resp.Success(c, account)
}
func updateAccount(c *gin.Context) {
	var account model.Account
	if err := c.ShouldBindJSON(&account); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccountUpdate(&account, c.Request.Context()); err != nil {
		accountError(c, err)
		return
	}
	resp.Success(c, account)
}
func deleteAccount(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccountDel(id, c.Request.Context()); err != nil {
		accountError(c, err)
		return
	}
	resp.Success(c, nil)
}
func accountError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, op.ErrAccountNotFound) {
		status = http.StatusNotFound
	}
	resp.Error(c, status, err.Error())
}
