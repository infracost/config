# Contributing

## Releasing

Version tags are created by the tag-release workflow. Run it on the head of `main`:

```sh
gh workflow run tag-release.yml -f tag=vX.Y.Z -f sha=$(git rev-parse origin/main) -f message="What changed"
```
