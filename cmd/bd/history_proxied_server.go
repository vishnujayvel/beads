package main

import (
	"context"
)

func runHistoryProxiedServer(ctx context.Context, issueID string, limit int, showEvents bool) error {
	uw, err := openProxiedListUOW(ctx)
	if err != nil {
		return HandleError("%v", err)
	}
	defer uw.Close(ctx)

	issueID, err = resolveProxiedArgID(ctx, uw, issueID)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	return runHistory(ctx, uw.IssueUseCase(), issueID, limit, showEvents)
}
