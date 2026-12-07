package legacyruntime.oracle;

import com.huawei.it.roma.liveops.app.common.dao.ElasticsearchDao;
import com.huawei.it.roma.liveops.app.common.dao.ElasticsearchQuery;
import com.huawei.it.roma.liveops.app.controller.LimitConfigController;
import com.huawei.it.roma.liveops.app.controller.LimitConfigManageController;
import com.huawei.it.roma.liveops.app.controller.RouterController;
import com.huawei.it.roma.liveops.app.entity.LimitConfig;
import com.huawei.it.roma.liveops.app.entity.RequestData;
import com.huawei.it.roma.liveops.app.entity.RequestMonitor;
import com.huawei.it.roma.liveops.app.entity.RouterData;
import com.huawei.it.roma.liveops.app.service.LimitConfigService;
import com.huawei.it.roma.liveops.app.service.impl.LimitConfigServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.LimitConfigBatchServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.RouterDataServiceImpl;
import com.huawei.it.roma.liveops.bean.exception.CommonExceptionHandler;
import com.huawei.it.roma.liveops.bean.exception.ElasticSearchOperationException;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.annotation.JsonInclude;
import org.elasticsearch.common.xcontent.DeprecationHandler;
import org.elasticsearch.common.xcontent.NamedXContentRegistry;
import org.elasticsearch.common.xcontent.XContentParser;
import org.elasticsearch.common.xcontent.json.JsonXContent;
import java.time.LocalDate;
import java.time.format.DateTimeFormatter;
import java.util.*;
import java.util.regex.Pattern;
import org.elasticsearch.index.query.BoolQueryBuilder;
import org.elasticsearch.index.query.MatchAllQueryBuilder;
import org.elasticsearch.index.query.MatchQueryBuilder;
import org.elasticsearch.index.query.QueryBuilder;
import org.elasticsearch.index.query.TermQueryBuilder;
import org.elasticsearch.index.query.WildcardQueryBuilder;
import org.elasticsearch.search.sort.SortOrder;
import org.springframework.boot.ApplicationRunner;
import org.springframework.boot.web.context.WebServerInitializedEvent;
import org.springframework.context.event.EventListener;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;

@SpringBootConfiguration
@EnableAutoConfiguration
@Import({LimitConfigController.class, LimitConfigManageController.class, RouterController.class,
    LimitConfigServiceImpl.class, LimitConfigBatchServiceImpl.class, RouterDataServiceImpl.class, CommonExceptionHandler.class})
public class LegacyRuntimeOracle {
    public static void main(String[] args) {
        SpringApplication.run(LegacyRuntimeOracle.class, args);
    }

    @EventListener
    public void port(WebServerInitializedEvent event) {
        System.out.println("ORACLE_PORT=" + event.getWebServer().getPort());
    }

    @Bean
    MemoryDao elasticsearchDao() {
        return new MemoryDao();
    }

    @Bean
    ApplicationRunner fixture(LimitConfigService service, MemoryDao dao) {
        return args -> {
            LimitConfig first = new LimitConfig();
            first.setId("rule-a"); first.setAppid("one"); first.setUrl("/sample/a");
            first.setCreateBy("owner"); first.setLastUpdateDate("2025-01-02");
            dao.save("limitconfig", first.getId(), first);
            LimitConfig second = new LimitConfig();
            second.setId("rule-b"); second.setAppid("two"); second.setUrl("/sample/b");
            second.setLastUpdateDate("2025-01-01"); second.setRouterId("bound");
            second.setNeedAuthorize(false);
            dao.save("limitconfig", second.getId(), second);
            RouterData router = new RouterData();
            router.setId("default-router"); router.setIsDefault(true);
            router.setUrlType("https://"); router.setDomainName("fixture.invalid");
            dao.save("ops_router_t", router.getId(), router);
            for (int i = 1; i <= 2; i++) {
                RequestData row = new RequestData();
                row.setDataId("request-" + i); row.setApiId("rule-a");
                row.setCreateDate("2025-01-0" + i); row.setMethod("GET");
                if (i == 2) row.setInfo("");
                service.saveData(row);
            }
            LocalDate today = LocalDate.now();
            sample(service, "today-A", "rule-a", "success", day(today));
            sample(service, "today-B", "rule-a", "SUCCESS", day(today));
            sample(service, "week-6", "rule-a", null, day(today.minusDays(6)));
            sample(service, "week-7", "rule-a", "fail", day(today.minusDays(7)));
            sample(service, "future", "rule-a", "fail", day(today.plusDays(1)));
            sample(service, "year-cutoff", "rule-a", "success", day(today.withDayOfMonth(1).minusYears(1)));
            sample(service, "year-after", "rule-a", "success", day(today.withDayOfMonth(1).minusYears(1).plusDays(1)));
            sample(service, "null-day", "broken", "success", null);
            sample(service, "bad-day", "bad-date", "success", "not-a-day");
            System.out.println("ORACLE_READY");
        };
    }

    static String day(LocalDate day) { return day.format(DateTimeFormatter.BASIC_ISO_DATE); }

    static void sample(LimitConfigService service, String id, String api, String status, String day) {
        RequestMonitor row = new RequestMonitor();
        row.setDataId(id); row.setApiId(api); row.setStatus(status); row.setCreateDate(day);
        service.saveRequestMonitor(row);
    }

    static class MemoryDao extends ElasticsearchDao {
        private final ObjectMapper mapper = new ObjectMapper().setSerializationInclusion(JsonInclude.Include.NON_NULL);
        private final Map<String, Map<String, Object>> indexes = new LinkedHashMap<>();

        @Override public <T> void save(String index, String id, T value) {
            indexes.computeIfAbsent(index, unused -> new LinkedHashMap<>()).put(id, object(value));
        }

        @Override public void deleteById(String index, String id) {
            if (indexes.containsKey(index)) indexes.get(index).remove(id);
        }

        @Override public <T> void updateById(String index, String id, T update) {
            Map<String, Object> values = indexes.getOrDefault(index, Collections.emptyMap());
            if (!values.containsKey(id)) throw new ElasticSearchOperationException("更新失败");
            Map<String, Object> target = object(values.get(id));
            merge(target, object(update));
            values.put(id, target);
        }

        @SuppressWarnings("unchecked")
        private void merge(Map<String, Object> target, Map<String, Object> update) {
            for (Map.Entry<String, Object> entry : update.entrySet()) {
                Object previous = target.get(entry.getKey());
                if (previous instanceof Map && entry.getValue() instanceof Map) {
                    merge((Map<String, Object>) previous, (Map<String, Object>) entry.getValue());
                } else {
                    target.put(entry.getKey(), entry.getValue());
                }
            }
        }

        @Override public <T> void deleteByCondition(String index, Class<T> type, QueryBuilder condition) {
            Map<String, Object> rows = indexes.get(index);
            if (rows != null) rows.values().removeIf(row -> matches(condition, object(row)));
        }

        @Override public <T> List<T> search(ElasticsearchQuery query, Class<T> type) {
            Map<String, Object> index = indexes.getOrDefault(query.getIndexName(), Collections.emptyMap());
            List<Map.Entry<String, Object>> matching = new ArrayList<>();
            for (Map.Entry<String, Object> row : index.entrySet())
                if (matches(query.getCondition(), object(row.getValue()))) matching.add(row);

            if (query.getOrderField() != null) {
                Comparator<Map.Entry<String, Object>> sorter = Comparator.comparing(
                    row -> (String) object(row.getValue()).get(field(query.getOrderField())),
                    Comparator.nullsLast(query.getOrder() == SortOrder.DESC ? Comparator.<String>reverseOrder() : Comparator.<String>naturalOrder()));
                matching.sort(sorter.thenComparing(Map.Entry::getKey));
            }
            query.setTotal(Math.min(matching.size(), 10000));
            int size = query.getPageSize() == 0 ? 9999 : Math.min(query.getPageSize(), 9999);
            int offset = Math.max(0, (query.getPageNumber()-1)*query.getPageSize());
            if ((long) size + offset > 10000) throw new ElasticSearchOperationException("查找失败");
            List<T> out = new ArrayList<>();
            for (int i = offset; i < Math.min(matching.size(), offset + size); i++)
                out.add(mapper.convertValue(matching.get(i).getValue(), type));
            return out;
        }

        @SuppressWarnings("unchecked")
        Map<String, Object> object(Object value) { return mapper.convertValue(value, Map.class); }
        String field(String name) { return name.replace(".keyword", ""); }

        TermQueryBuilder readSerializedTerm(TermQueryBuilder query) {
            try (XContentParser parser = JsonXContent.jsonXContent.createParser(
                    NamedXContentRegistry.EMPTY, DeprecationHandler.THROW_UNSUPPORTED_OPERATION, query.toString())) {
                parser.nextToken();
                parser.nextToken();
                parser.nextToken();
                TermQueryBuilder parsed = TermQueryBuilder.fromXContent(parser);
                if (!"]".equals(parsed.value())) throw new AssertionError("array term decoding changed");
                System.out.println("ORACLE_BATCH_ARRAY_TERM");
                return parsed;
            } catch (Exception e) {
                throw new ElasticSearchOperationException("查找失败", e);
            }
        }

        boolean matches(QueryBuilder query, Map<String, Object> value) {
            if (query == null || query instanceof MatchAllQueryBuilder) return true;
            if (query instanceof BoolQueryBuilder) {
                for (QueryBuilder must : ((BoolQueryBuilder) query).must())
                    if (!matches(must, value)) return false;
                return true;
            }
            if (query instanceof TermQueryBuilder) {
                TermQueryBuilder term = (TermQueryBuilder) query;
                if (term.value() instanceof Object[]) term = readSerializedTerm(term);
                Object got = value.get(field(term.fieldName()));
                return got != null && Objects.equals(String.valueOf(got), String.valueOf(term.value()));
            }
            if (query instanceof MatchQueryBuilder) {
                MatchQueryBuilder match = (MatchQueryBuilder) query;
                Object got = value.get(field(match.fieldName()));
                return got != null && Objects.equals(String.valueOf(got), String.valueOf(match.value()));
            }
            if (query instanceof WildcardQueryBuilder) {
                WildcardQueryBuilder wildcard = (WildcardQueryBuilder) query;
                Object got = value.get(field(wildcard.fieldName()));
                if (got == null) return false;
                StringBuilder re = new StringBuilder("(?s)^");
                String expression = wildcard.value();
                for (int i = 0; i < expression.length(); i++) {
                    char c = expression.charAt(i);
                    if (c == '\\' && i+1 < expression.length())
                        re.append(Pattern.quote(String.valueOf(expression.charAt(++i))));
                    else if (c == '*') re.append(".*");
                    else if (c == '?') re.append('.');
                    else re.append(Pattern.quote(String.valueOf(c)));
                }
                return Pattern.matches(re.append('$').toString(), String.valueOf(got));
            }
            throw new AssertionError("Unexpected query " + query.getClass());
        }
    }
}
