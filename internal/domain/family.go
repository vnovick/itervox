package domain

// IssueFamily is an issue's place under its parent issue (#398): the
// parent and every sub-issue of that parent. Parent is nil when the issue
// has no parent.
type IssueFamily struct {
	Parent *FamilyMember
	// Children are all the parent's sub-issues, the issue itself among
	// them. Empty without a parent.
	Children []FamilyMember
}

// FamilyMember is one issue of an IssueFamily.
type FamilyMember struct {
	Identifier string
	// BranchName is the issue's own branch when the tracker reports one
	// (Linear's branchName); nil otherwise.
	BranchName *string
}
