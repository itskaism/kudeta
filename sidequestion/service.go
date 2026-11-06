// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"context"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// SideQuestionService answers one question with one provider completion. It
// owns no harness, tool executor, transcript or failover chain.
type SideQuestionService struct{ Provider llm.Provider }

// Answer is the accumulated reply plus its usage. ToolUse records that the
// model asked for a tool the side channel cannot run.
type Answer struct {
	Text    string
	Usage   llm.Usage
	ToolUse bool
}

// Answer performs a single completion. A streaming reply is accumulated from
// events and requires a message_stop; partial text and usage survive failure.
// Empty text without a tool call is an error, while a tool-only reply gets the
// fixed notice explaining that side questions cannot execute tools.
func (s SideQuestionService) Answer(ctx context.Context, req llm.CompletionRequest, streaming bool, update func(Answer)) (out Answer, err error) {
	if streaming {
		var stopped bool
		for event, streamErr := range s.Provider.Stream(ctx, req) {
			if streamErr != nil {
				err = streamErr
				break
			}
			switch event.Type {
			case llm.SETextDelta:
				out.Text += event.Text
			case llm.SEToolUseStart:
				out.ToolUse = true
			case llm.SEMessageStart, llm.SEMessageDelta:
				out.Usage.Add(event.Usage)
			case llm.SEMessageStop:
				stopped = true
			}
			if update != nil {
				update(out)
			}
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
		}
		if err == nil && !stopped {
			err = errSideModelInterrupted
		}
	} else {
		var msg llm.Message
		var stop string
		msg, stop, out.Usage, err = s.Provider.Complete(ctx, req)
		_ = stop
		out.Text, out.ToolUse = msg.Text(), len(msg.ToolUses()) > 0
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && strings.TrimSpace(out.Text) == "" {
		if out.ToolUse {
			out.Text = "Side questions cannot execute tool operations; please send operation requests in the main session."
		} else {
			err = errSideNoAnswer
		}
	}
	return out, err
}
