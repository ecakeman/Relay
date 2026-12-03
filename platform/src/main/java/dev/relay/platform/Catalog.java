package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.UUID;

@Service
class Catalog {
    enum Resource {
        POOL("pools", "id,name,base_url,headers,enabled,created_at,config_version"),
        ACCOUNT(
                "accounts",
                "id,pool_id,owner_id,name,max_concurrency,enabled,created_at,config_version"),
        MODEL("models", "id,name,enabled,created_at,config_version"),
        MAPPING(
                "mappings",
                "id,pool_id,model_id,upstream_model,protocol,capabilities,enabled,created_at,config_version");
        final String table;
        final String columns;

        Resource(String table, String columns) {
            this.table = table;
            this.columns = columns;
        }

        String label() {
            return name().toLowerCase(java.util.Locale.ROOT);
        }

        String projection() {
            if (this != ACCOUNT && this != POOL) return columns;
            return columns
                    + ",(SELECT"
                    + " json_build_object('status',h.status,'health',h.health,'current_concurrency',h.current_concurrency,'cooldown_until',h.cooldown_until,'observed_at',h.updated_at)"
                    + " FROM resource_health h WHERE h.resource_type='"
                    + label()
                    + "' AND h.resource_id=r.id ORDER BY h.updated_at DESC,h.instance_id LIMIT 1)"
                    + " AS runtime";
        }

        static Resource path(String path) {
            for (var r : values()) if (r.table.equals(path)) return r;
            throw ApiFault.missing();
        }
    }

    private final Rows rows;
    private final ConfigStore config;
    private final Credentials credentials;

    Catalog(Rows rows, ConfigStore config, Credentials credentials) {
        this.rows = rows;
        this.config = config;
        this.credentials = credentials;
    }

    Rows.Page publicPools(Map<String, String> query) {
        return rows.page(
                "id,name",
                "FROM pools WHERE enabled AND NOT deleted",
                "created_at DESC,id",
                query,
                List.of());
    }

    Rows.Page list(Resource resource, Map<String, String> query) {
        StringBuilder from = new StringBuilder("FROM " + resource.table + " r WHERE NOT deleted");
        List<Object> args = new ArrayList<>();
        if (resource == Resource.ACCOUNT || resource == Resource.MAPPING) {
            var filters =
                    resource == Resource.ACCOUNT
                            ? List.of("pool_id", "owner_id")
                            : List.of("pool_id", "model_id");
            for (String field : filters)
                if (query.containsKey(field)) {
                    from.append(" AND ").append(field).append("=?");
                    args.add(Fields.uuid(query.get(field)));
                }
        }
        return rows.page(resource.projection(), from.toString(), "created_at DESC,id", query, args);
    }

    ObjectNode get(Resource resource, UUID id) {
        return rows.one(
                "SELECT "
                        + resource.projection()
                        + " FROM "
                        + resource.table
                        + " r WHERE id=? AND NOT deleted",
                id);
    }

    @Transactional
    public ObjectNode save(
            Identity.Actor actor, Resource resource, UUID existing, ObjectNode body) {
        if (resource != Resource.ACCOUNT) actor.admin();
        long version = config.nextVersion();
        boolean create = existing == null;
        UUID id = create ? UUID.randomUUID() : existing;
        ObjectNode previous = create ? rows.json.createObjectNode() : get(resource, id);
        ObjectNode data = previous.deepCopy();
        data.setAll(body);
        boolean enabled = Fields.enabled(data, true);
        switch (resource) {
            case POOL -> {
                String name = Fields.name(data), url = Fields.url(data);
                if(!create && !sameOrigin(previous.path("base_url").textValue(),url)
                        && Boolean.TRUE.equals(rows.db.queryForObject("SELECT EXISTS(SELECT 1 FROM accounts WHERE pool_id=? AND NOT deleted)",Boolean.class,id)))
                    throw ApiFault.conflict("Withdraw contributed accounts before changing the upstream origin");
                String headers =
                        Fields.headers(
                                        data.has("headers")
                                                ? data.get("headers")
                                                : rows.json.createObjectNode())
                                .toString();
                if (create)
                    rows.db.update(
                            "INSERT INTO pools(name,base_url,headers,enabled,config_version,id)"
                                    + " VALUES(?,?,?::jsonb,?,?,?)",
                            name,
                            url,
                            headers,
                            enabled,
                            version,
                            id);
                else
                    rows.db.update(
                            "UPDATE pools SET"
                                + " name=?,base_url=?,headers=?::jsonb,enabled=?,config_version=?"
                                + " WHERE id=?",
                            name,
                            url,
                            headers,
                            enabled,
                            version,
                            id);
            }
            case MODEL -> {
                String name = Fields.name(data);
                if (create)
                    rows.db.update(
                            "INSERT INTO models(name,enabled,config_version,id) VALUES(?,?,?,?)",
                            name,
                            enabled,
                            version,
                            id);
                else
                    rows.db.update(
                            "UPDATE models SET name=?,enabled=?,config_version=? WHERE id=?",
                            name,
                            enabled,
                            version,
                            id);
            }
            case MAPPING -> {
                UUID model = Fields.id(data, "model_id"), pool = Fields.id(data, "pool_id");
                get(Resource.MODEL, model);
                get(Resource.POOL, pool);
                String upstream = Fields.text(data, "upstream_model", 200),
                        protocol = Fields.protocol(data);
                String caps =
                        Fields.capabilities(
                                        data.has("capabilities")
                                                ? data.get("capabilities")
                                                : rows.json.createArrayNode())
                                .toString();
                if (create)
                    rows.db.update(
                            "INSERT INTO"
                                + " mappings(model_id,pool_id,upstream_model,protocol,capabilities,enabled,config_version,id)"
                                + " VALUES(?,?,?,?,?::jsonb,?,?,?)",
                            model,
                            pool,
                            upstream,
                            protocol,
                            caps,
                            enabled,
                            version,
                            id);
                else
                    rows.db.update(
                            "UPDATE mappings SET"
                                + " model_id=?,pool_id=?,upstream_model=?,protocol=?,capabilities=?::jsonb,enabled=?,config_version=?"
                                + " WHERE id=?",
                            model,
                            pool,
                            upstream,
                            protocol,
                            caps,
                            enabled,
                            version,
                            id);
            }
            case ACCOUNT -> saveAccount(actor, id, previous, data, create, enabled, version);
        }
        config.snapshot(version, resource.label(), id, create ? "create" : "update");
        return get(resource, id);
    }

    private static boolean sameOrigin(String left,String right) {
        // Both URLs have normalized lowercase scheme/host and no explicit default port.
        var a=java.net.URI.create(left); var b=java.net.URI.create(right);
        return a.getScheme().equals(b.getScheme()) && a.getRawAuthority().equals(b.getRawAuthority());
    }

    private void saveAccount(
            Identity.Actor actor,
            UUID id,
            ObjectNode previous,
            ObjectNode data,
            boolean create,
            boolean enabled,
            long version) {
        if (!create) actor.owner(Fields.id(previous, "owner_id"));
        UUID pool = Fields.id(data, "pool_id"),
                owner = data.has("owner_id") ? Fields.id(data, "owner_id") : actor.id();
        if (!create
                && (!pool.equals(Fields.id(previous, "pool_id"))
                        || !owner.equals(Fields.id(previous, "owner_id"))))
            throw ApiFault.invalid("Account pool and contributor are fixed");
        if (create) {
            actor.owner(owner);
            if (!Boolean.TRUE.equals(
                    rows.db.queryForObject(
                            "SELECT EXISTS(SELECT 1 FROM members WHERE id=? AND enabled)",
                            Boolean.class,
                            owner))) throw ApiFault.invalid("Contributor unavailable");
            if (!get(Resource.POOL, pool).path("enabled").asBoolean())
                throw ApiFault.invalid("Pool disabled");
        }
        String name = Fields.name(data);
        int capacity = Fields.capacity(data, 5);
        Credentials.Sealed sealed =
                (create || data.has("credential"))
                        ? credentials.seal(Fields.text(data, "credential", 8192))
                        : null;
        if (create)
            rows.db.update(
                    "INSERT INTO"
                        + " accounts(id,pool_id,owner_id,name,secret_enc,credential_fingerprint,max_concurrency,enabled,config_version)"
                        + " VALUES(?,?,?,?,?,?,?,?,?)",
                    id,
                    pool,
                    owner,
                    name,
                    sealed.ciphertext(),sealed.fingerprint(),
                    capacity,
                    enabled,
                    version);
        else
            rows.db.update(
                    "UPDATE accounts SET"
                        + " name=?,max_concurrency=?,enabled=?,secret_enc=coalesce(?,secret_enc),credential_fingerprint=coalesce(?,credential_fingerprint),config_version=?"
                        + " WHERE id=?",
                    name,
                    capacity,
                    enabled,
                    sealed==null?null:sealed.ciphertext(),sealed==null?null:sealed.fingerprint(),
                    version,
                    id);
    }

    @Transactional
    public void delete(Identity.Actor actor, Resource resource, UUID id) {
        if (resource != Resource.ACCOUNT) actor.admin();
        long version = config.nextVersion();
        var previous = get(resource, id);
        if (resource == Resource.ACCOUNT) actor.owner(Fields.id(previous, "owner_id"));
        rows.db.update(
                "UPDATE "
                        + resource.table
                        + " SET deleted=true,enabled=false,config_version=? WHERE id=?",
                version,
                id);
        if (resource == Resource.POOL) {
            rows.db.update(
                    "UPDATE accounts SET deleted=true,enabled=false,config_version=? WHERE"
                            + " pool_id=? AND NOT deleted",
                    version,
                    id);
            rows.db.update(
                    "UPDATE mappings SET deleted=true,enabled=false,config_version=? WHERE"
                            + " pool_id=? AND NOT deleted",
                    version,
                    id);
        } else if (resource == Resource.MODEL) {
            rows.db.update(
                    "UPDATE mappings SET deleted=true,enabled=false,config_version=? WHERE"
                            + " model_id=? AND NOT deleted",
                    version,
                    id);
        }
        config.snapshot(version, resource.label(), id, "delete");
    }
}
