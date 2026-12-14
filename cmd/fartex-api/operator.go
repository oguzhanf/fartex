package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

func operatorCommand(ctx context.Context, out io.Writer, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	db, err := openKitCommandDB(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return runOperatorCommand(ctx, out, db, args)
}

func runOperatorCommand(ctx context.Context, out io.Writer, store auth.OperatorStore, args []string) error {
	command, ok := auth.ParseOperatorCommand(args)
	if !ok {
		return errors.New("Invalid operator command. Use add, list, disable ID or link ID.")
	}
	service := &auth.OperatorService{Store: store}
	var token string
	var err error
	switch command.Action {
	case "list":
		var operators []auth.Operator
		operators, err = service.ListOperators(ctx)
		if err == nil {
			if operators == nil {
				operators = []auth.Operator{}
			}
			return json.NewEncoder(out).Encode(operators)
		}
	case "add":
		_, token, err = service.AddOperator(ctx, command.Name, command.Investigator, command.Approver, command.Admin)
	case "link":
		token, err = service.NewOperatorLink(ctx, command.ID)
	case "disable":
		err = service.DisableOperator(ctx, command.ID)
	}
	switch {
	case errors.Is(err, auth.ErrOperatorExists), errors.Is(err, auth.ErrOperatorUnavailable):
		return err
	case err != nil:
		return errors.New("Fartex could not complete the operator command. Check the database and operator arguments.")
	case token != "":
		_, err = fmt.Fprintln(out, token)
	}
	return err
}
