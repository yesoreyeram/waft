module github.com/yesoreyeram/waft/transform

go 1.27

require (
	github.com/yesoreyeram/waft/faults v0.0.0-00010101000000-000000000000
	github.com/yesoreyeram/waft/frame v0.0.0-00010101000000-000000000000
)

replace (
	github.com/yesoreyeram/waft/faults => ../faults
	github.com/yesoreyeram/waft/frame => ../frame
)
