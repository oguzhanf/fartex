FROM node:22.23.5-bookworm-slim AS build
WORKDIR /src/site
COPY site/package.json site/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY site/ ./
RUN npm run build && touch dist/.nojekyll

FROM scratch AS export
COPY --from=build /src/site/dist/ /
