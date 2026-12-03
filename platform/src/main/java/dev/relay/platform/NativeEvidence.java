package dev.relay.platform;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Pattern;

/** The gateway has already removed free text; enforce the same allowlist at persistence. */
final class NativeEvidence {
    private static final Pattern TOKEN=Pattern.compile("[A-Za-z0-9_.:-]{1,100}");
    private static final List<String> SECRET_PREFIXES=List.of("bearer","sk-","sk_","rk-","rk_","relay-","relay_","ghp_","github_pat_","eyj","akia","xoxb-","xoxp-","aiza");
    private static final Set<String> PARAMETERS=Set.of("model","input","messages","tools","tool_choice","max_tokens","max_output_tokens","max_completion_tokens","stream","temperature","response_format","previous_response_id","metadata","top_p","instructions","reasoning","output_config");
    private static final Set<String> STATUSES=Set.of("failed","error","cancelled","incomplete","overloaded","invalid_request");
    private static final Set<String> MESSAGES=Set.of("Internal server error","Rate limit exceeded","Service unavailable","Overloaded","Invalid API key","Bad request");

    static String token(String value) {
        if(value==null || !TOKEN.matcher(value).matches()) return null;
        String lower=value.toLowerCase(Locale.ROOT);
        return SECRET_PREFIXES.stream().anyMatch(lower::startsWith)?null:value;
    }

    static void error(JsonNode raw,ObjectNode result) {
        for(String key:List.of("type","code")) {
            String value=token(raw.path(key).textValue());
            if(value!=null) result.put(key,value);
        }
        String param=token(raw.path("param").textValue());
        if(param!=null && PARAMETERS.contains(param.split("\\.",2)[0])) result.put("param",param);
        String status=raw.path("status").asText("");
        if(STATUSES.contains(status)) result.put("status",status);
        else if(raw.path("status").isIntegralNumber() && raw.path("status").canConvertToInt()) {
            int code=raw.path("status").intValue();
            if(code>=400 && code<=599) result.put("status",code);
        }
        String type=raw.path("event_type").asText("");
        if(type.equals("error") || type.equals("response.failed")) result.put("event_type",type);
        String message=raw.path("message").asText("");
        if(MESSAGES.contains(message)) result.put("message",message);
        if(result.isEmpty()) result.put("type","upstream_error");
    }
}
