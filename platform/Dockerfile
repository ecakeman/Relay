FROM maven:3.9-eclipse-temurin-21 AS build
WORKDIR /src/platform
COPY platform/pom.xml .
COPY proto /src/proto
COPY platform/src src
RUN --mount=type=cache,target=/root/.m2 mvn -B --no-transfer-progress -DskipTests package

FROM eclipse-temurin:21-jre-noble
WORKDIR /app
COPY --from=build /src/platform/target/platform-1.0.0.jar platform.jar
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "/app/platform.jar"]
