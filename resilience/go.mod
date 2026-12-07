module github.com/yesoreyeram/waft/resilience

go 1.27

require (
	github.com/yesoreyeram/waft/faults v0.0.0-00010101000000-000000000000
	github.com/yesoreyeram/waft/testkit v0.0.0-00010101000000-000000000000
	golang.org/x/time v0.16.0
)

replace (
	github.com/yesoreyeram/waft/faults => ../faults
	github.com/yesoreyeram/waft/testkit => ../testkit
)
