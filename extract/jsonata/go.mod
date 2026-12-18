module github.com/yesoreyeram/waft/extract/jsonata

go 1.27

require (
	github.com/blues/jsonata-go v1.5.4
	github.com/yesoreyeram/waft/extract v0.0.0-00010101000000-000000000000
	github.com/yesoreyeram/waft/faults v0.0.0-00010101000000-000000000000
	github.com/yesoreyeram/waft/frame v0.0.0-00010101000000-000000000000
)

replace (
	github.com/yesoreyeram/waft/extract => ../
	github.com/yesoreyeram/waft/faults => ../../faults
	github.com/yesoreyeram/waft/frame => ../../frame
)
