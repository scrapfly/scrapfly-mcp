package browser

import (
	"encoding/json"
	"fmt"

	"github.com/chromedp/cdproto/accessibility"
)

// CallOnElement runs functionDeclaration, a JavaScript function whose `this` is the element take_snapshot lists under
// uid, with arguments, and answers the value it returns. An exception it throws is the error.
func (s *Session) CallOnElement(uid, functionDeclaration string, arguments ...any) (json.RawMessage, error) {
	s.Page.mu.Lock()
	params := s.Page.axTreeParams()
	s.Page.mu.Unlock()

	treeResult, err := s.SendCDP("Accessibility.getFullAXTree", params)
	if err != nil {
		return nil, err
	}
	var tree struct {
		Nodes []*accessibility.Node `json:"nodes"`
	}
	if err := json.Unmarshal(treeResult, &tree); err != nil {
		return nil, fmt.Errorf("read the accessibility tree: %w", err)
	}
	var backendNodeID int64
	for _, node := range tree.Nodes {
		if string(node.NodeID) == uid {
			backendNodeID = int64(node.BackendDOMNodeID)
			break
		}
	}
	if backendNodeID == 0 {
		return nil, fmt.Errorf("no element %s on the page: take a fresh snapshot", uid)
	}

	return s.CallOnBackendNode(backendNodeID, functionDeclaration, arguments...)
}

// CallOnBackendNode runs functionDeclaration, a JavaScript function whose `this` is the DOM node backendNodeID, with
// arguments, and answers the value it returns. An exception it throws is the error.
func (s *Session) CallOnBackendNode(backendNodeID int64, functionDeclaration string, arguments ...any) (json.RawMessage, error) {
	resolveResult, err := s.SendCDP("DOM.resolveNode", map[string]any{"backendNodeId": backendNodeID})
	if err != nil {
		return nil, err
	}
	var resolved struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := json.Unmarshal(resolveResult, &resolved); err != nil || resolved.Object.ObjectID == "" {
		return nil, fmt.Errorf("node %d is no longer in the page: take a fresh snapshot", backendNodeID)
	}

	callArguments := make([]map[string]any, len(arguments))
	for i, argument := range arguments {
		callArguments[i] = map[string]any{"value": argument}
	}
	callResult, err := s.SendCDP("Runtime.callFunctionOn", map[string]any{
		"objectId":            resolved.Object.ObjectID,
		"functionDeclaration": functionDeclaration,
		"arguments":           callArguments,
		"returnByValue":       true,
		"silent":              true,
	})
	if err != nil {
		return nil, err
	}
	var called struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(callResult, &called); err != nil {
		return nil, fmt.Errorf("read the call's result: %w", err)
	}
	if called.ExceptionDetails != nil {
		if called.ExceptionDetails.Exception.Description != "" {
			return nil, fmt.Errorf("%s", called.ExceptionDetails.Exception.Description)
		}
		return nil, fmt.Errorf("%s", called.ExceptionDetails.Text)
	}
	return called.Result.Value, nil
}
