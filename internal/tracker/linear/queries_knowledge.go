package linear

// Project knowledge queries (the project brief). Every Linear schema field
// below that no other query in this package reads is an ASSUMPTION from
// Linear's public GraphQL API — the repository vendors no schema — and is
// kept in this one file, exercised by fixture tests
// (knowledge_test.go):
//
//   - projects(filter: {slugId: {eq}}) — the issue filter's
//     project: {slugId: {eq}} is used elsewhere; the top-level projects
//     filter with the same comparator is assumed.
//   - Project.url / description / content / updatedAt,
//     Project.documents { id title content url updatedAt },
//     Project.initiatives { id name description url updatedAt },
//     Project.projectMilestones { id name description updatedAt }.
//   - Issue.parent (nested), ProjectMilestone.description.
//
// A wrong assumption surfaces as a GraphQL error from these two queries
// only: the reader returns it and the run gets no project context.

// knowledgeDocsFirst bounds how many project documents one read returns.
const knowledgeDocsFirst = 20

// knowledgeInitiativesFirst bounds how many initiatives one read returns.
const knowledgeInitiativesFirst = 5

// knowledgeMilestonesFirst bounds how many milestones one read returns.
const knowledgeMilestonesFirst = 25

// QueryProjectContext reads one project's overview, documents, initiatives
// and milestones by slug.
const QueryProjectContext = `
query ItervoxProjectContext($slug: String!, $docsFirst: Int!, $initiativesFirst: Int!, $milestonesFirst: Int!) {
  projects(filter: {slugId: {eq: $slug}}, first: 1) {
    nodes {
      id
      name
      slugId
      url
      description
      content
      updatedAt
      documents(first: $docsFirst) {
        nodes { id title content url updatedAt }
      }
      initiatives(first: $initiativesFirst) {
        nodes { id name description url updatedAt }
      }
      projectMilestones(first: $milestonesFirst) {
        nodes { id name description updatedAt }
      }
    }
  }
}`

// QueryIssueGoalChain reads an issue's project, milestone and parent chain
// (three levels: tracker.GoalChainMaxDepth).
const QueryIssueGoalChain = `
query ItervoxIssueGoalChain($id: String!) {
  issue(id: $id) {
    id
    project { slugId }
    projectMilestone { id name description }
    parent {
      id identifier title description url
      parent {
        id identifier title description url
        parent { id identifier title description url }
      }
    }
  }
}`
