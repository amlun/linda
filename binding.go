package linda

import "reflect"

// brokerPlan is the dispatch chosen for one broker when Init binds it.
// The runtime keeps this value for the life of that initialization and does
// not probe the broker again. Fast paths are limited to the concrete built-in
// drivers. A wrapper that embeds *RedisBroker or *PostgresBroker promotes
// their methods; selecting those promotions would skip an override of Reserve,
// MigrateExpiredJobs, or the legacy acknowledgement methods.
type brokerPlan struct {
	lease LeaseBroker
	ready ReserveReadyBroker
	renew LeaseRenewer
}

func planBroker(b Broker) brokerPlan {
	if isNilDriver(b) {
		return brokerPlan{}
	}
	switch concrete := b.(type) {
	case *RedisBroker:
		return brokerPlan{ready: concrete}
	case *PostgresBroker:
		return brokerPlan{lease: concrete, renew: concrete}
	default:
		if embedsBuiltinBroker(b) {
			return brokerPlan{}
		}
		var plan brokerPlan
		plan.lease, _ = b.(LeaseBroker)
		plan.renew, _ = b.(LeaseRenewer)
		return plan
	}
}

// embedsBuiltinBroker reports whether b is a struct that anonymously embeds a
// built-in broker. A named field does not count: the wrapper then implements
// only the methods it declares.
func embedsBuiltinBroker(b Broker) bool {
	if isNilDriver(b) {
		return false
	}
	return typeEmbedsBuiltin(reflect.TypeOf(b), 0)
}

func typeEmbedsBuiltin(t reflect.Type, depth int) bool {
	if t == nil || depth > 8 {
		return false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	redisBroker := reflect.TypeOf(RedisBroker{})
	postgresBroker := reflect.TypeOf(PostgresBroker{})
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.Anonymous {
			continue
		}
		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if fieldType == redisBroker || fieldType == postgresBroker {
			return true
		}
		if typeEmbedsBuiltin(field.Type, depth+1) {
			return true
		}
	}
	return false
}
