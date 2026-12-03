package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.sql.DriverManager;
import java.time.Duration;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.boot.ApplicationArguments;
import org.springframework.boot.ApplicationRunner;
import org.springframework.boot.builder.SpringApplicationBuilder;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.boot.web.servlet.context.ServletWebServerInitializedEvent;
import org.springframework.context.ApplicationListener;
import org.springframework.context.annotation.Bean;
import org.springframework.core.Ordered;

@EnabledIfEnvironmentVariable(named="RELAY_PLATFORM_INTEGRATION",matches="1")
class FirstStartupTest {
    private static final class Gate implements ApplicationRunner, Ordered, ApplicationListener<ServletWebServerInitializedEvent> {
        final CountDownLatch beforeBootstrap=new CountDownLatch(1), proceed=new CountDownLatch(1);
        int port;
        public int getOrder() { return Ordered.HIGHEST_PRECEDENCE; }
        public void onApplicationEvent(ServletWebServerInitializedEvent event) { port=event.getWebServer().getPort(); }
        public void run(ApplicationArguments args) throws InterruptedException {
            beforeBootstrap.countDown();
            if(!proceed.await(30,TimeUnit.SECONDS)) throw new IllegalStateException("Test startup gate expired");
        }
    }

    @Test void firstReadyResponsePermitsImmediateAdministratorLogin() throws Exception {
        String schema="startup_"+UUID.randomUUID().toString().replace("-","");
        String dbUrl=System.getenv("DB_URL");
        var gate=new Gate();
        try(var connection=DriverManager.getConnection(dbUrl,System.getenv("DB_USER"),System.getenv("DB_PASSWORD"));var sql=connection.createStatement()) {
            sql.execute("CREATE SCHEMA "+schema);
            var boot=CompletableFuture.supplyAsync(()->new SpringApplicationBuilder(RelayPlatform.class)
                    .initializers(ctx->ctx.getBeanFactory().registerSingleton("firstStartupGate",gate))
                    .run("--server.port=0","--spring.datasource.url="+dbUrl+(dbUrl.contains("?")?"&":"?")+"currentSchema="+schema,
                            "--spring.flyway.schemas="+schema,"--spring.kafka.listener.auto-startup=false"));
            try {
                assertThat(gate.beforeBootstrap.await(30,TimeUnit.SECONDS)).isTrue();
                // Listening HTTP server, empty member table and bootstrap runner still blocked.
                try(var result=sql.executeQuery("SELECT count(*) FROM "+schema+".members")) { result.next(); assertThat(result.getInt(1)).isZero(); }
                var http=HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(4)).build();
                String url="http://127.0.0.1:"+gate.port+"/api";
                var health=HttpRequest.newBuilder(URI.create(url+"/health")).GET().build();
                assertThat(http.send(health,HttpResponse.BodyHandlers.ofString()).statusCode()).isEqualTo(503);
                gate.proceed.countDown();
                var ctx=boot.get(30,TimeUnit.SECONDS);
                assertThat(http.send(health,HttpResponse.BodyHandlers.ofString()).statusCode()).isEqualTo(200);
                String data=ctx.getBean(ObjectMapper.class).createObjectNode().put("email",System.getenv("BOOTSTRAP_EMAIL")).put("password",System.getenv("BOOTSTRAP_PASSWORD")).toString();
                var login=HttpRequest.newBuilder(URI.create(url+"/auth/login")).header("Content-Type","application/json").POST(HttpRequest.BodyPublishers.ofString(data)).build();
                var result=http.send(login,HttpResponse.BodyHandlers.ofString());
                assertThat(result.statusCode()).isEqualTo(200);
                assertThat(result.headers().firstValue("Set-Cookie")).isPresent();
            } finally {
                gate.proceed.countDown();
                try(var ctx=boot.get(35,TimeUnit.SECONDS)) { }
                sql.execute("DROP SCHEMA "+schema+" CASCADE");
            }
        }
    }
}
