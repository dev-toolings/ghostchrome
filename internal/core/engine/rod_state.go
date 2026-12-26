package engine

import (
	"reflect"
	"sync"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Rod v0.116.2 stores the last arguments of every successful CDP call in
// Browser.states. Page.cleanupStates removes the target, but leaves every
// (context, session, method) entry, including navigation URLs, behind.
// RemoveState is public, but its session keys are private. Isolate that
// dependency here until Rod provides session eviction. Check the exact
// pointer type before use, never assume an offset or mutate the map layout.
func forgetRodSession(browser *rod.Browser, id proto.TargetSessionID) {
	if browser == nil || id == "" {
		return
	}
	field := reflect.ValueOf(browser).Elem().FieldByName("states")
	if !field.IsValid() || field.Type() != reflect.TypeFor[*sync.Map]() || field.IsNil() {
		return
	}
	states := (*sync.Map)(field.UnsafePointer())
	states.Range(func(key, value any) bool {
		// A tab that closed itself skipped Rod's Page.Close. A new
		// attachment to the same target must keep its own page.
		if _, ok := key.(proto.TargetTargetID); ok {
			if p, ok := value.(*rod.Page); ok && p.SessionID == id {
				states.CompareAndDelete(key, p)
			}
			return true
		}
		if k := reflect.ValueOf(key); k.Kind() == reflect.Struct {
			s := k.FieldByName("sessionID")
			if s.IsValid() && s.Type() == reflect.TypeFor[proto.TargetSessionID]() && s.String() == string(id) {
				browser.RemoveState(key)
			}
		}
		return true
	})
}
