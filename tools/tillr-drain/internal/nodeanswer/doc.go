// tillr-arch: layer=12 imports=docintake,planner,policy,runhistory

// Package nodeanswer consumes workflow-node answers an older settlement recorded as
// blocked although the node's durable report ends in a readable done footer. Each item is
// consumed in its own write transaction, so one item's failure never undoes another's.
package nodeanswer
