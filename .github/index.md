# `.github`

<!-- Named index.md, not README.md: GitHub would show .github/README.md as the repository homepage instead of the root README. -->

GitHub configuration for the repository.

- **`workflows/ci.yml`** is the CI pipeline. It runs lint (fmt, vet, staticcheck, tidy, layers), tests with `-race` and govulncheck, using [`scripts/check.sh`](../scripts/check.sh). Its steps match the local ones.
- **`ISSUE_TEMPLATE/`** holds the templates for bugs and for new modules. The module template carries the definition of done that every module meets.
- **`pull_request_template.md`** is the checklist for every pull request.
- **`CODEOWNERS`** sets the required reviewers.
- **`dependabot.yml`** sets dependency update schedules for Go modules and GitHub Actions.
