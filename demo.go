package main

import (
	"context"
	"crypto/sha256"
	"fmt"
)

type demoRepo struct {
	label       string
	gitRefs     map[string]string
	issueList   []Issue
	commentList map[int][]Comment
	releaseList []Release
	assetData   map[int64]string
}

func (d demoRepo) name() string                                    { return d.label }
func (d demoRepo) refs(context.Context) (map[string]string, error) { return d.gitRefs, nil }
func (d demoRepo) issues(context.Context) ([]Issue, error)         { return d.issueList, nil }
func (d demoRepo) comments(_ context.Context, number int) ([]Comment, error) {
	return d.commentList[number], nil
}
func (d demoRepo) releases(context.Context) ([]Release, error) { return d.releaseList, nil }
func (d demoRepo) assets(_ context.Context, release Release) ([]Asset, error) {
	return release.Assets, nil
}
func (d demoRepo) digest(_ context.Context, asset Asset) (string, error) {
	data, ok := d.assetData[asset.ID]
	if !ok {
		return "", fmt.Errorf("demo asset data missing")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data))), nil
}

func demoRepos() (demoRepo, demoRepo) {
	mainSHA := "21db4db85a923658b76b38a50628b9e29f6a76f3"
	size := int64(3)
	source := demoRepo{
		label:       "github.com/example/atlas",
		gitRefs:     map[string]string{"refs/heads/main": mainSHA, "refs/heads/maintenance": mainSHA, "refs/tags/v1.0.0": mainSHA},
		issueList:   []Issue{{Number: 7, Title: "Document installation", Body: "Add Linux steps.", State: "open"}},
		commentList: map[int][]Comment{7: {{ID: 103, Body: "Linux steps added."}, {ID: 104, Body: "Windows steps are still missing."}}},
		releaseList: []Release{{ID: 1, Tag: "v1.0.0", Assets: []Asset{{ID: 1, Name: "atlas-linux.zip", Size: &size}, {ID: 2, Name: "checksums.txt"}}}},
		assetData:   map[int64]string{1: "abc"},
	}
	target := demoRepo{
		label:       "codeberg.org/example/atlas",
		gitRefs:     map[string]string{"refs/heads/main": mainSHA, "refs/tags/v1.0.0": mainSHA},
		issueList:   []Issue{{Number: 2, Title: "Document installation", Body: "Add Linux steps.", State: "open"}},
		commentList: map[int][]Comment{2: {{ID: 201, Body: "Linux steps added."}}},
		releaseList: []Release{{ID: 10, Tag: "v1.0.0", Assets: []Asset{{ID: 10, Name: "atlas-linux.zip", Size: &size}}}},
		assetData:   map[int64]string{10: "abd"},
	}
	return source, target
}
