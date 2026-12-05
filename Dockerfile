FROM node:22-alpine
RUN apk add --no-cache ffmpeg
WORKDIR /app
COPY server.js lib.js fxdrome.js grabsong.js ./
ENV NODE_ENV=production
RUN mkdir -p /data/fxdrome /data/grabsong && chown -R node:node /data
USER node
EXPOSE 3000 3001
HEALTHCHECK --interval=30s --timeout=5s CMD ["node", "server.js", "--healthcheck"]
CMD ["node", "server.js"]
