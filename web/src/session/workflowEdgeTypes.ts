// workflowEdgeTypes.ts -- the workflow canvas's edge types: the one type
// stepsToEdges gives every edge (workflowGraphModel.ts's WORKFLOW_EDGE_TYPE),
// drawn by WorkflowEdgeLine. Its own module, so a test can check that every
// type the model gives is one the canvas draws.
import type { EdgeTypes } from '@xyflow/react'

import { WorkflowEdgeLine } from './WorkflowEdgeLine'
import { WORKFLOW_EDGE_TYPE } from './workflowGraphModel'

/** EDGE_TYPES is the canvas's edge types: the one stepsToEdges gives every edge, drawn by WorkflowEdgeLine. */
export const EDGE_TYPES: EdgeTypes = { [WORKFLOW_EDGE_TYPE]: WorkflowEdgeLine }
