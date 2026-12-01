# Playwright's image carries the browser and nothing else: the npm package is the test
# project's dependency, so it is installed here rather than assumed. The tag pins the
# browser build and the npm version together, which is the pair that has to agree.
FROM mcr.microsoft.com/playwright:v1.49.1-jammy

WORKDIR /tests

RUN npm install --no-fund --no-audit playwright@1.49.1

ENV NODE_PATH=/tests/node_modules
