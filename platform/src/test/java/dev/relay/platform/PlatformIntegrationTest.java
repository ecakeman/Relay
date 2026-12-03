package dev.relay.platform;

import static org.assertj.core.api.Assertions.*;
import static org.awaitility.Awaitility.await;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.*;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.*;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import jakarta.servlet.http.Cookie;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.test.web.servlet.MockMvc;

import java.time.Duration;
import java.time.Instant;
import java.util.Map;
import java.util.UUID;

@SpringBootTest
@AutoConfigureMockMvc
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class PlatformIntegrationTest {
    @Autowired Identity identity;
    @Autowired Catalog catalog;
    @Autowired ConfigStore config;
    @Autowired Rows rows;
    @Autowired ObjectMapper json;
    @Autowired MockMvc mvc;
    @Autowired Reports reports;
    @Autowired KafkaTemplate<String, String> kafka;
    private static final Duration WAIT = Duration.ofSeconds(35);

    private ObjectNode obj() {
        return json.createObjectNode();
    }

    private Identity.Actor admin() {
        return identity.authenticate(
                identity.login(
                                obj().put("email", System.getenv("BOOTSTRAP_EMAIL"))
                                        .put("password", System.getenv("BOOTSTRAP_PASSWORD")))
                        .token());
    }

    private ObjectNode pool(Identity.Actor admin) {
        return catalog.save(
                admin,
                Catalog.Resource.POOL,
                null,
                obj().put("name", "verify-" + UUID.randomUUID()).put("base_url", "http://mock/"+UUID.randomUUID()+"/v1"));
    }

    @Test void configurationUniquenessIncludesContributionReplacementAndSoftDeletion() {
        var admin=admin(); var p=pool(admin);
        var duplicate=obj().put("name","alias-"+UUID.randomUUID()).put("base_url",p.path("base_url").asText().replace("http://mock","HTTP://MOCK:80")+"/");
        assertThatThrownBy(()->catalog.save(admin,Catalog.Resource.POOL,null,duplicate)).isInstanceOf(org.springframework.dao.DataIntegrityViolationException.class);
        var first=identity.register(registration(admin));
        var original=contribute(first,id(p));
        var second=obj().put("pool_id",id(p).toString()).put("name","duplicate").put("credential"," upstream-test-only ");
        assertThatThrownBy(()->catalog.save(admin,Catalog.Resource.ACCOUNT,null,second)).isInstanceOf(org.springframework.dao.DataIntegrityViolationException.class);
        var newAccount=obj().put("pool_id",id(p).toString()).put("name","second").put("credential","upstream-second");
        var created=catalog.save(admin,Catalog.Resource.ACCOUNT,null,newAccount);
        assertThatThrownBy(()->catalog.save(admin,Catalog.Resource.ACCOUNT,id(created),obj().put("credential","upstream-test-only"))).isInstanceOf(org.springframework.dao.DataIntegrityViolationException.class);
        assertThatThrownBy(()->catalog.save(admin,Catalog.Resource.ACCOUNT,null,newAccount)).isInstanceOf(org.springframework.dao.DataIntegrityViolationException.class);
        catalog.delete(admin,Catalog.Resource.ACCOUNT,id(original));
        catalog.save(admin,Catalog.Resource.ACCOUNT,null,second);
        var model=obj().put("name","reuse-"+UUID.randomUUID());
        var firstModel=catalog.save(admin,Catalog.Resource.MODEL,null,model);
        catalog.delete(admin,Catalog.Resource.MODEL,id(firstModel));
        assertThat(id(catalog.save(admin,Catalog.Resource.MODEL,null,model))).isNotEqualTo(id(firstModel));
        catalog.delete(admin,Catalog.Resource.POOL,id(p));
        duplicate.put("name",p.path("name").asText());
        assertThat(id(catalog.save(admin,Catalog.Resource.POOL,null,duplicate))).isNotEqualTo(id(p));
    }

    private ObjectNode registration(Identity.Actor admin) {
        return obj().put("email", UUID.randomUUID() + "@test.invalid")
                .put("password", "only-in-integration")
                .put("invite_code", identity.invite(admin).path("code").textValue());
    }

    private ObjectNode contribute(Identity.Login member, UUID pool) {
        return catalog.save(identity.authenticate(member.token()), Catalog.Resource.ACCOUNT, null,
                obj().put("name", "Test contribution").put("credential", "upstream-test-only").put("pool_id", pool.toString()));
    }

    @Test void contributedAccountKeepsItsOriginUntilWithdrawal() {
        var actor=admin(); var p=pool(actor); var member=identity.register(registration(actor));
        var a=contribute(member,id(p));
        String old=p.path("base_url").textValue();
        catalog.save(actor,Catalog.Resource.ACCOUNT,id(a),obj().put("enabled",false));
        for(String next:java.util.List.of(old.replace("http:","https:"),old.replace("mock/","mock:1234/"),old.replace("mock/","other-site/")))
            assertThatThrownBy(()->catalog.save(actor,Catalog.Resource.POOL,id(p),obj().put("base_url",next))).isInstanceOf(ApiFault.class);
        assertThat(catalog.save(actor,Catalog.Resource.POOL,id(p),obj().put("base_url",old.replace("http://mock/","HTTP://MOCK:80/")+"/new-path")).path("base_url").textValue()).isEqualTo(old+"/new-path");
        catalog.delete(actor,Catalog.Resource.ACCOUNT,id(a));
        String migrated=old.replace("mock/","other-site/");
        assertThat(catalog.save(actor,Catalog.Resource.POOL,id(p),obj().put("base_url",migrated)).path("base_url").textValue()).isEqualTo(migrated);
    }

    @Test void oversizedConfigurationReturns413AndRollsBackBusinessChangeAndOutbox() throws Exception {
        var actor=admin(); var memberSession=identity.login(obj().put("email",System.getenv("BOOTSTRAP_EMAIL")).put("password",System.getenv("BOOTSTRAP_PASSWORD")));
        var registration=registration(actor);
        var before=config.status().get("version");
        String prefix="size-test-"+UUID.randomUUID();
        var headers=obj();
        for(int i=0;i<30;i++) headers.put("X-Option-"+i,"v".repeat(2048));
        try {
            for(int i=0;i<15;i++) rows.db.update("INSERT INTO pools(id,name,base_url,headers,config_version) VALUES(?,?,?,?::jsonb,0)",UUID.randomUUID(),prefix+i,"http://demo/"+prefix+i,headers.toString());
            mvc.perform(post("/api/models").cookie(new Cookie(WebAccess.COOKIE,memberSession.token())).contentType("application/json").content(obj().put("name",prefix).toString()))
                    .andExpect(status().isPayloadTooLarge()).andExpect(jsonPath("$.error.code").value("configuration_too_large"));
            mvc.perform(post("/api/auth/register").contentType("application/json").content(registration.toString()))
                    .andExpect(status().isPayloadTooLarge()).andExpect(cookie().doesNotExist(WebAccess.COOKIE));
            assertThat(rows.db.queryForObject("SELECT count(*) FROM members WHERE email=?",Integer.class,registration.path("email").textValue())).isZero();
            assertThat(rows.db.queryForObject("SELECT used_by IS NULL AND used_at IS NULL FROM invitations WHERE code_hash=?",Boolean.class,
                    Credentials.hash(registration.path("invite_code").textValue()))).isTrue();
            assertThat(config.status().get("version")).isEqualTo(before);
            assertThat(rows.db.queryForObject("SELECT count(*) FROM models WHERE name=?",Integer.class,prefix)).isZero();
            assertThat(rows.db.queryForObject("SELECT count(*) FROM config_outbox WHERE version>?",Integer.class,before)).isZero();
        } finally { rows.db.update("DELETE FROM pools WHERE left(name,?)=?",prefix.length(),prefix); }
    }

    @Test void concurrentWritesProduceContiguousCompleteSnapshots() throws Exception {
        var actor=admin();
        var start=new java.util.concurrent.CountDownLatch(1);
        var old=(Number)config.status().get("version");
        try (var threads=java.util.concurrent.Executors.newFixedThreadPool(2)) {
            java.util.concurrent.Callable<ObjectNode> create=()->{
                start.await();
                return catalog.save(actor,Catalog.Resource.MODEL,null,obj().put("name","concurrent-"+UUID.randomUUID()));
            };
            var first=threads.submit(create); var second=threads.submit(create);
            start.countDown();
            var left=first.get(10,java.util.concurrent.TimeUnit.SECONDS);
            var right=second.get(10,java.util.concurrent.TimeUnit.SECONDS);
            long earlier=Math.min(left.path("config_version").asLong(),right.path("config_version").asLong());
            long later=Math.max(left.path("config_version").asLong(),right.path("config_version").asLong());
            assertThat(earlier).isEqualTo(old.longValue()+1);
            assertThat(later).isEqualTo(earlier+1);
            var finalSnapshot=rows.db.queryForObject("SELECT payload::jsonb->'models' FROM config_outbox WHERE version=?",String.class,later);
            assertThat(finalSnapshot).contains(id(left).toString(),id(right).toString());
        }
    }

    @Test void staleObservationsCountAsUnknownAndDisabledResourcesLeaveTheSummary() throws Exception {
        var actor=admin(); var p=pool(actor); String id=id(p).toString();
        var before=reports.summary().get("pools").get("unknown");
        var stale=event("resource_observed").put("instance_id","verify-stale").put("resource_type","pool").put("resource_id",id).put("status","healthy").put("observed_at",Instant.now().minusSeconds(365).toString());
        deliver("relay.runtime-events",id,stale);
        await().atMost(WAIT).untilAsserted(()->assertThat(reports.history(Map.of("resource_id",id)).total()).isOne());
        assertThat(reports.summary().get("pools").get("unknown")).isEqualTo(before);
        catalog.save(actor,Catalog.Resource.POOL,id(p),obj().put("enabled",false));
        assertThat(reports.summary().get("pools").get("unknown")).isEqualTo(before-1);
    }

    private ObjectNode event(String kind) {
        return obj().put("schema_version", 1)
                .put("event_id", UUID.randomUUID().toString())
                .put("kind", kind);
    }

    private void deliver(String topic, String key, ObjectNode e) throws Exception {
        kafka.send(topic, key, e.toString()).get(10, java.util.concurrent.TimeUnit.SECONDS);
    }

    private UUID id(ObjectNode e) {
        return Fields.id(e, "id");
    }

    @Test
    void httpAuthorizationAndContributorLifecycle() throws Exception {
        var a = admin();
        var p = pool(a);
        var body = registration(a);
        var register =
                mvc.perform(
                                post("/api/auth/register")
                                        .contentType("application/json")
                                        .content(body.toString()))
                        .andExpect(status().isOk())
                        .andExpect(jsonPath("$.role").value("member"))
                        .andReturn()
                        .getResponse();
        assertThat(register.getHeader("Set-Cookie")).contains("HttpOnly", "SameSite=Strict");
        Cookie session = register.getCookie(WebAccess.COOKIE);
        mvc.perform(
                        post("/api/pools")
                                .cookie(session)
                                .contentType("application/json")
                                .content("{}"))
                .andExpect(status().isForbidden());
        mvc.perform(get("/api/usage")).andExpect(status().isUnauthorized());
        var user = json.readTree(register.getContentAsString());
        mvc.perform(get("/api/accounts").cookie(session).param("owner_id",user.path("id").asText()))
                .andExpect(status().isOk()).andExpect(jsonPath("$.total").value(0));
        mvc.perform(post("/api/accounts").cookie(session).contentType("application/json")
                        .content(obj().put("name","Account").put("pool_id",id(p).toString()).put("credential","upstream-test-only").toString()))
                .andExpect(status().isOk());
        var result =
                mvc.perform(
                                get("/api/accounts")
                                        .cookie(session)
                                        .param("owner_id", user.path("id").asText()))
                        .andExpect(status().isOk())
                        .andExpect(jsonPath("$.total").value(1))
                        .andReturn()
                        .getResponse()
                        .getContentAsString();
        assertThat(result).doesNotContain("secret_enc", "credential", "upstream-test-only");
        String account = json.readTree(result).path("items").get(0).path("id").asText();
        mvc.perform(delete("/api/accounts/" + account).cookie(session))
                .andExpect(status().isNoContent());
        var key =
                mvc.perform(
                                post("/api/keys")
                                        .cookie(session)
                                        .contentType("application/json")
                                        .content("{\"name\":\"device\"}"))
                        .andExpect(status().isOk())
                        .andExpect(jsonPath("$.token").isString())
                        .andReturn()
                        .getResponse()
                        .getContentAsString();
        mvc.perform(get("/api/keys").cookie(session))
                .andExpect(jsonPath("$.items[0].token").doesNotExist());
        mvc.perform(delete("/api/keys/" + json.readTree(key).path("id").asText()).cookie(session))
                .andExpect(status().isNoContent());
        assertThat(identity.authenticate(session.getValue()).id().toString())
                .isEqualTo(user.path("id").asText());
        var bad = body.deepCopy().put("email", UUID.randomUUID()+"@test.invalid");
        assertThatThrownBy(() -> identity.register(bad)).isInstanceOf(ApiFault.class);
        assertThat(
                        rows.db.queryForObject(
                                "SELECT count(*) FROM members WHERE email=?",
                                Long.class,
                                bad.path("email").asText()))
                .isZero();
    }

    @Test
    void publishesConsistentEncryptedSnapshotsAndPersistsPerGatewayAcks() throws Exception {
        var a = admin();
        var p = pool(a);
        var member = identity.register(registration(a));
        contribute(member,id(p));
        var model =
                catalog.save(
                        a,
                        Catalog.Resource.MODEL,
                        null,
                        obj().put("name", "model-" + UUID.randomUUID()));
        var mapping =
                obj().put("model_id", id(model).toString())
                        .put("pool_id", id(p).toString())
                        .put("upstream_model", "test-upstream")
                        .put("protocol", "messages");
        mapping.putArray("capabilities").add("stream");
        var created = catalog.save(a, Catalog.Resource.MAPPING, null, mapping);
        long v = created.path("config_version").longValue();
        String snapshot =
                rows.db.queryForObject(
                        "SELECT payload FROM config_outbox WHERE version=?", String.class, v);
        assertThat(snapshot)
                .contains("secret_enc", id(model).toString(), id(p).toString())
                .doesNotContain("upstream-test-only");
        await().atMost(WAIT)
                .untilAsserted(
                        () ->
                                assertThat(
                                                ((Number) config.status().get("published_version"))
                                                        .longValue())
                                        .isGreaterThanOrEqualTo(v));
        String first = "verify-A-" + UUID.randomUUID(), second = "verify-B-" + UUID.randomUUID();
        var starts = Instant.now().minusSeconds(2).toString();
        var boots = Map.of(first, UUID.randomUUID().toString(), second, UUID.randomUUID().toString());
        for (String instance : new String[] {first, second}) {
            deliver("relay.runtime-events", instance, event("gateway_heartbeat")
                    .put("instance_id", instance).put("boot_id", boots.get(instance)).put("boot_started_at", starts)
                    .put("config_version", v).put("observed_at", Instant.now().toString()));
            deliver(
                    "relay.config-ack",
                    instance,
                    event("config_ack")
                            .put("instance_id", instance)
                            .put("boot_id", boots.get(instance)).put("boot_started_at", starts)
                            .put("version", v)
                            .put("status", "applied")
                            .put("observed_at", Instant.now().toString()));
        }
        deliver(
                "relay.config-ack",
                first,
                event("config_ack")
                        .put("instance_id", first)
                        .put("boot_id", boots.get(first)).put("boot_started_at", starts)
                        .put("version", v - 1)
                        .put("status", "rejected")
                        .put("observed_at", Instant.now().toString()));
        await().atMost(WAIT)
                .untilAsserted(
                        () ->
                                assertThat(
                                                rows.db.queryForObject(
                                                        "SELECT count(*) FROM instance_ack WHERE"
                                                            + " instance_id IN (?,?) AND version=?"
                                                            + " AND status='applied'",
                                                        Integer.class,
                                                        first,
                                                        second,
                                                        v))
                                        .isEqualTo(2));
        assertThat(config.status().get("instances").toString()).contains(first, second);
        catalog.delete(a, Catalog.Resource.POOL, id(p));
        assertThat(
                        catalog.list(Catalog.Resource.MAPPING, Map.of("pool_id", id(p).toString()))
                                .total())
                .isZero();
    }

    @Test
    void kafkaNormalizationAndReplayOnlyCountEachRequestOnce() throws Exception {
        var a = admin();
        var p = pool(a);
        var u = identity.register(registration(a));
        String member = u.member().path("id").asText(), instance = "usage-fixture";
        var account = contribute(u,id(p));
        String now = Instant.now().toString();
        var request =
                event("request_finished")
                        .put("request_id", UUID.randomUUID().toString())
                        .put("member_id", member)
                        .put("owner_id", member)
                        .put("pool_id", id(p).toString())
                        .put("account_id", id(account).toString())
                        .put("instance_id", instance)
                        .put("protocol", "messages")
                        .put("operation", "generate")
                        .put("status", "succeeded")
                        .put("started_at", now)
                        .put("finished_at", now)
                        .put("http_status", 200)
                        .put("latency_ms", 2)
                        .put("config_version", 1);
        request.putObject("native")
                .put("http_status", 200)
                .putObject("usage")
                .put("input_tokens", 10)
                .put("output_tokens", 7)
                .put("cache_read_input_tokens", 4);
        String rid = request.path("request_id").textValue();
        deliver("relay.runtime-events", rid, request);
        deliver("relay.runtime-events", rid, request);
        deliver(
                "relay.runtime-events",
                rid,
                request.deepCopy().put("event_id", UUID.randomUUID().toString()));
        String countId = UUID.randomUUID().toString();
        var count =
                request.deepCopy()
                        .put("request_id", countId)
                        .put("event_id", UUID.randomUUID().toString())
                        .put("operation", "count_tokens");
        count.putObject("native").putObject("usage").put("input_tokens", 111);
        deliver("relay.runtime-events", countId, count);
        var filter = Map.of("owner_id", member);
        await().atMost(WAIT)
                .untilAsserted(
                        () -> {
                            var usage = reports.usage(filter);
                            assertThat(usage.path("requests").asLong()).isEqualTo(2);
                            assertThat(usage.path("input_tokens").asLong()).isEqualTo(14);
                            assertThat(usage.path("reported").asLong()).isEqualTo(1);
                            assertThat(usage.path("estimated").asLong()).isEqualTo(1);
                            assertThat(reports.requests(filter).total()).isEqualTo(2);
                            assertThat(
                                            reports.detail(UUID.fromString(rid))
                                                    .path("native")
                                                    .path("usage")
                                                    .path("cache_read_input_tokens")
                                                    .asInt())
                                    .isEqualTo(4);
                        });
    }

    @Test
    void historyKeepsStateChangesAndQuarantinesUnknownEvents() throws Exception {
        var p = pool(admin());
        String id = id(p).toString();
        Instant base = Instant.now();
        for (int i = 0; i < 3; i++)
            deliver(
                    "relay.runtime-events",
                    id,
                    event("resource_observed")
                            .put("instance_id", "verify")
                            .put("resource_type", "pool")
                            .put("resource_id", id)
                            .put("status", i == 2 ? "cooldown" : "healthy")
                            .put("observed_at", base.plusMillis(i).toString()));
        deliver(
                "relay.runtime-events",
                id,
                event("resource_observed")
                        .put("instance_id", "verify")
                        .put("resource_type", "pool")
                        .put("resource_id", id)
                        .put("status", "degraded")
                        .put("observed_at", base.minusSeconds(30).toString()));
        int before = rows.db.queryForObject("SELECT count(*) FROM rejected_events", Integer.class);
        deliver("relay.runtime-events", id, event("invalid-fixture"));
        await().atMost(WAIT)
                .untilAsserted(
                        () -> {
                            var history = reports.history(Map.of("resource_id", id));
                            assertThat(history.total()).isEqualTo(2);
                            assertThat(history.items().getFirst().path("status").textValue())
                                    .isEqualTo("cooldown");
                            assertThat(reports.summary().get("pools").get("cooldown")).isPositive();
                            assertThat(
                                            rows.db.queryForObject(
                                                    "SELECT count(*) FROM rejected_events",
                                                    Integer.class))
                                    .isGreaterThan(before);
                        });
    }
}
