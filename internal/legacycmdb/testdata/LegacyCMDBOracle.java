package legacycmdb.oracle;

import com.alibaba.fastjson.JSON;
import com.huawei.it.roma.liveops.app.controller.authority.RoleController;
import com.huawei.it.roma.liveops.app.controller.authority.AuthorityController;
import com.huawei.it.roma.liveops.app.service.authority.impl.RoleServiceImpl;
import com.huawei.it.roma.liveops.app.common.aspect.PermissionCheckAspect;
import com.huawei.it.roma.liveops.app.common.aspect.AuthorityAspect;
import com.huawei.it.roma.liveops.app.controller.ModelInstanceController;
import com.huawei.it.roma.liveops.app.service.impl.ModelInstanceServiceImpl;
import com.huawei.it.roma.liveops.app.service.common.impl.CommonServiceImpl;
import com.huawei.it.roma.liveops.app.controller.AssociationController;
import com.huawei.it.roma.liveops.app.controller.ModelAssociationController;
import com.huawei.it.roma.liveops.app.controller.ModelColumnsController;
import com.huawei.it.roma.liveops.app.controller.ModelController;
import com.huawei.it.roma.liveops.app.controller.ModelGroupController;
import com.huawei.it.roma.liveops.app.controller.HostController;
import com.huawei.it.roma.liveops.app.controller.model.SourceManagerController;
import com.huawei.it.roma.liveops.app.common.CommonHelp;
import com.huawei.it.roma.liveops.app.config.CommonConfig;
import com.huawei.it.roma.liveops.app.config.StackConfig;
import com.huawei.it.roma.liveops.app.dao.ElasticsearchDao;
import com.huawei.it.roma.liveops.app.dao.ElasticsearchQuery;
import com.huawei.it.roma.liveops.app.dao.mysql.SaltMasterConfigDao;
import com.huawei.it.roma.liveops.app.exception.ValidExceptionHandler;
import com.huawei.it.roma.liveops.app.service.ApiService;
import com.huawei.it.roma.liveops.app.service.HostRegionService;
import com.huawei.it.roma.liveops.app.service.job.JobScanService;
import com.huawei.it.roma.liveops.app.service.impl.DynamicGroupServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.HostServiceImpl;
import com.huawei.it.roma.liveops.app.service.model.impl.SourceManagerServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.AssociationServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.BusinessModelServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.ModelAssociationServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.ModelColumnsServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.ModelGroupServiceImpl;
import com.huawei.it.roma.liveops.app.service.impl.ModelServiceImpl;
import java.util.*;
import java.util.regex.Pattern;
import java.io.IOException;
import java.util.concurrent.Executor;
import org.apache.http.HttpHost;
import org.apache.lucene.analysis.TokenStream;
import org.apache.lucene.analysis.standard.StandardAnalyzer;
import org.apache.lucene.analysis.tokenattributes.CharTermAttribute;
import org.apache.lucene.util.automaton.CharacterRunAutomaton;
import org.apache.lucene.util.automaton.RegExp;
import org.elasticsearch.action.bulk.BulkRequest;
import org.elasticsearch.action.update.UpdateRequest;
import org.elasticsearch.client.RestClient;
import org.elasticsearch.client.RestHighLevelClient;
import org.elasticsearch.index.query.*;
import org.elasticsearch.search.sort.FieldSortBuilder;
import org.elasticsearch.search.sort.SortOrder;
import org.springframework.boot.ApplicationRunner;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.web.context.WebServerInitializedEvent;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.support.PropertySourcesPlaceholderConfigurer;
import org.springframework.context.event.EventListener;
import org.springframework.data.domain.Pageable;
import org.springframework.data.elasticsearch.core.*;
import org.springframework.data.elasticsearch.core.mapping.IndexCoordinates;
import org.springframework.data.elasticsearch.core.query.NativeSearchQuery;
import org.springframework.data.elasticsearch.core.query.Query;
import org.springframework.web.bind.annotation.*;

@SpringBootConfiguration
@EnableAutoConfiguration
@org.springframework.context.annotation.EnableAspectJAutoProxy(proxyTargetClass=true)
@Import({RoleController.class,AuthorityController.class,RoleServiceImpl.class,PermissionCheckAspect.class,AuthorityAspect.class,ModelInstanceController.class,ModelInstanceServiceImpl.class,CommonServiceImpl.class,ModelGroupController.class, ModelController.class, ModelColumnsController.class,
         AssociationController.class, ModelAssociationController.class, ValidExceptionHandler.class,
         ModelGroupServiceImpl.class, ModelServiceImpl.class, ModelColumnsServiceImpl.class,
         AssociationServiceImpl.class, ModelAssociationServiceImpl.class, BusinessModelServiceImpl.class,
         HostController.class, HostServiceImpl.class, SourceManagerController.class, SourceManagerServiceImpl.class,
         CommonHelp.class, CommonConfig.class, StackConfig.class, DynamicGroupServiceImpl.class,
         LegacyCMDBOracle.StateController.class})
public class LegacyCMDBOracle {
    public static void main(String[] args) {
        SpringApplication.run(LegacyCMDBOracle.class, args);
    }

    @EventListener
    public void port(WebServerInitializedEvent event) {
        System.out.println("ORACLE_PORT=" + event.getWebServer().getPort());
    }

    @Bean ApplicationRunner ready() {
        return args -> System.out.println("ORACLE_READY");
    }

    @Bean static PropertySourcesPlaceholderConfigurer fixtureProperties() {
        PropertySourcesPlaceholderConfigurer config = new PropertySourcesPlaceholderConfigurer();
        config.setIgnoreUnresolvablePlaceholders(true);
        return config;
    }
    private static <T> T unavailable(Class<T> type) {
        return type.cast(java.lang.reflect.Proxy.newProxyInstance(type.getClassLoader(), new Class[]{type}, (obj, method, arguments) -> {
            if (method.getDeclaringClass() == Object.class) return "unused " + type.getSimpleName() + " provider";
            throw new AssertionError("Unexpected call to " + type.getSimpleName() + "." + method.getName());
        }));
    }
    @Bean SaltMasterConfigDao unusedSaltMaster() { return unavailable(SaltMasterConfigDao.class); }
    @Bean HostRegionService unusedHostRegion() { return unavailable(HostRegionService.class); }
    @Bean JobScanService unusedJobScan() { return unavailable(JobScanService.class); }
    @Bean(name = "myTaskExecutor") Executor unusedHostExecutor() {
        return task -> { throw new AssertionError("Unexpected host job"); };
    }
    @Bean ApiService unavailableMetrics() { return requests -> null; }

    @Bean MemoryDao elasticsearchDao() {
        return new MemoryDao();
    }

    // The template constructor requires a client. No query runs through it.
    @Bean(destroyMethod = "close") RestHighLevelClient localClient() {
        return new RestHighLevelClient(RestClient.builder(new HttpHost("127.0.0.1", 1)));
    }

    @Bean MemoryTemplate elasticsearchRestTemplate(MemoryDao dao, RestHighLevelClient localClient) {
        return new MemoryTemplate(dao, localClient);
    }

    @RestController public static class StateController {
        private final MemoryDao dao;

        StateController(MemoryDao dao) {
            this.dao = dao;
        }

        @GetMapping("/__oracle/state") public Object state() {
            return dao.snapshot();
        }

        @PostMapping("/__oracle/seed") public void seed(@RequestBody Map<String, List<Map<String, Object>>> data) {
            dao.seed(data);
        }

        @PostMapping("/__oracle/unseed") public void unseed(@RequestBody Map<String, List<Map<String, Object>>> data) {
            dao.unseed(data);
        }
    }

    static final class MemoryTemplate extends ElasticsearchRestTemplate {
        final MemoryDao dao;

        MemoryTemplate(MemoryDao dao, RestHighLevelClient client) {
            super(client);
            this.dao = dao;
        }

        @Override public <T> T get(String id, Class<T> type, IndexCoordinates index) {
            return dao.get(index.getIndexName(), id, type);
        }

        @Override public long count(Query query, Class<?> type, IndexCoordinates index) {
            return dao.select(index.getIndexName(), ((NativeSearchQuery) query).getQuery()).size();
        }

        @Override public <T> SearchHits<T> search(Query query, Class<T> type, IndexCoordinates index) {
            String name = index.getIndexName();
            NativeSearchQuery nativeQuery = (NativeSearchQuery) query;
            List<Map<String, Object>> matches = dao.select(name, nativeQuery.getQuery());
            if (nativeQuery.getElasticsearchSorts() != null && !nativeQuery.getElasticsearchSorts().isEmpty()) {
                FieldSortBuilder sort = (FieldSortBuilder) nativeQuery.getElasticsearchSorts().get(0);
                Comparator<String> direction = sort.order() == SortOrder.DESC ? Comparator.reverseOrder() : Comparator.naturalOrder();
                matches.sort(Comparator.comparing(row -> {
                    Object value = row.get(MemoryDao.field(sort.getFieldName()));
                    return value == null ? null : String.valueOf(value);
                }, Comparator.nullsLast(direction)));
            }
            Pageable page = query.getPageable();
            long offset = page.isPaged() ? page.getOffset() : 0;
            int size = page.isPaged() ? page.getPageSize() : matches.size();
            List<SearchHit<T>> hits = new ArrayList<>();
            for (long i = offset; i < matches.size() && i - offset < size; i++) {
                Map<String, Object> row = matches.get((int) i);
                hits.add(new SearchHit<>(name, (String) row.get("id"), null, 1F, null, null, dao.read(row, type)));
            }
            return new SearchHitsImpl<>(matches.size(), TotalHitsRelation.EQUAL_TO, 1F, null, hits, null, null);
        }

        @Override public <T> T execute(ClientCallback<T> call) {
            throw new AssertionError("The offline oracle cannot use the Elasticsearch network client");
        }
    }

    static final class MemoryDao extends ElasticsearchDao {
        final Map<String, LinkedHashMap<String, Map<String, Object>>> storage = new LinkedHashMap<>();

        Map<String, Map<String, Object>> index(String name) {
            return storage.computeIfAbsent(name, key -> new LinkedHashMap<>());
        }

        synchronized void seed(Map<String, List<Map<String, Object>>> data) {
            data.forEach((index, rows) -> rows.forEach(row -> index(index).put((String) row.get("id"), row)));
        }

        synchronized void unseed(Map<String, List<Map<String, Object>>> data) {
            data.forEach((index, rows) -> rows.forEach(row -> index(index).remove((String) row.get("id"))));
        }

        synchronized Object snapshot() {
            Map<String, List<Map<String, Object>>> state = new LinkedHashMap<>();
            storage.forEach((name, rows) -> {
                if (!rows.isEmpty()) state.put(name, new ArrayList<>(rows.values()));
            });
            return state;
        }

        @Override public synchronized <T> T get(String index, String id, Class<T> type) {
            return read(index(index).get(id), type);
        }

        @Override public synchronized <T> T searchOne(String index, QueryBuilder query, Class<T> type) {
            List<Map<String, Object>> rows = select(index, query);
            return rows.isEmpty() ? null : read(rows.get(0), type);
        }

        @Override public synchronized <T> List<T> search(ElasticsearchQuery query, Class<T> type) {
            List<Map<String, Object>> rows = select(query.getIndexName(), query.getCondition());
            if (query.getOrderField() != null) {
                Comparator<Double> direction = query.getOrder() == SortOrder.DESC
                        ? Comparator.reverseOrder() : Comparator.naturalOrder();
                rows.sort(Comparator.comparing(row -> {
                    Number key = (Number) row.get(query.getOrderField());
                    return key == null ? null : key.doubleValue();
                }, Comparator.nullsLast(direction)));
            }
            query.setTotal(rows.size());
            int size = query.getPageSize() == 0 ? 9999 : query.getPageSize();
            int from = query.getPageSize() == 0 ? 0 : (query.getPageNumber() - 1) * size;
            List<T> result = new ArrayList<>();
            for (int i = from; i < rows.size() && i - from < size; i++) result.add(read(rows.get(i), type));
            return result;
        }

        @Override public synchronized <T> void save(String index, T value) {
            Map<String, Object> row = object(value);
            index(index).put((String) row.get("id"), row);
        }

        @Override public synchronized <T> void updateById(String index, String id, T value) {
            merge(index, id, object(value));
        }

        @Override public synchronized void bathUpdate(BulkRequest batch) {
            batch.requests().forEach(write -> {
                UpdateRequest update = (UpdateRequest) write;
                merge(update.index(), update.id(), update.doc().sourceAsMap());
            });
        }

        @Override public synchronized void deleteByCondition(String index, QueryBuilder condition) {
            index(index).entrySet().removeIf(entry -> matches(condition, entry.getValue()));
        }
        @Override public synchronized void deleteById(String index, String id) {
            index(index).remove(id);
        }

        @Override public synchronized <T> void deleteByMap(String index, Map<String, Object> conditions) {
            index(index).entrySet().removeIf(row -> conditions.entrySet().stream()
                    .allMatch(c -> term(row.getValue(), c.getKey(), c.getValue())));
        }

        void merge(String index, String id, Map<String, Object> patch) {
            Map<String, Object> row = index(index).get(id);
            if (row != null) row.putAll(patch);
        }

        synchronized List<Map<String, Object>> select(String index, QueryBuilder query) {
            List<Map<String, Object>> out = new ArrayList<>();
            for (Map<String, Object> row : index(index).values()) {
                if (matches(query, row)) out.add(row);
            }
            return out;
        }

        private boolean matches(QueryBuilder query, Map<String, Object> row) {
            if (query == null) return true;
            if (query instanceof BoolQueryBuilder) {
                BoolQueryBuilder bool = (BoolQueryBuilder) query;
                if (!bool.must().stream().allMatch(part -> matches(part, row))
                        || !bool.filter().stream().allMatch(part -> matches(part, row))
                        || bool.mustNot().stream().anyMatch(part -> matches(part, row))) return false;
                return bool.should().isEmpty() || !bool.must().isEmpty() || !bool.filter().isEmpty()
                        || bool.should().stream().anyMatch(part -> matches(part, row));
            }
            if (query instanceof TermQueryBuilder) {
                TermQueryBuilder term = (TermQueryBuilder) query;
                return term(row, term.fieldName(), term.value());
            }
            if (query instanceof TermsQueryBuilder) {
                TermsQueryBuilder terms = (TermsQueryBuilder) query;
                return terms.values().stream().anyMatch(value -> term(row, terms.fieldName(), value));
            }
            if (query instanceof ExistsQueryBuilder) {
                return row.get(field(((ExistsQueryBuilder) query).fieldName())) != null;
            }
            if (query instanceof NestedQueryBuilder) {
                NestedQueryBuilder nested = (NestedQueryBuilder) query;
                Object raw = row.get("service_group");
                List<?> entries = raw instanceof List ? (List<?>) raw : Collections.singletonList(raw);
                for (Object entry : entries) {
                    if (!(entry instanceof Map)) continue;
                    Map<String, Object> fields = new LinkedHashMap<>();
                    ((Map<?, ?>) entry).forEach((key, value) -> fields.put("service_group." + key, value));
                    if (matches(nested.query(), fields)) return true;
                }
                return false;
            }
            if (query instanceof RegexpQueryBuilder) {
                RegexpQueryBuilder regexp = (RegexpQueryBuilder) query;
                Object value = row.get(field(regexp.fieldName()));
                if (value == null) return false;
                CharacterRunAutomaton expression = new CharacterRunAutomaton(new RegExp(regexp.value()).toAutomaton());
                try (StandardAnalyzer analyzer = new StandardAnalyzer(); TokenStream words = analyzer.tokenStream(regexp.fieldName(), String.valueOf(value))) {
                    CharTermAttribute token = words.addAttribute(CharTermAttribute.class);
                    boolean found = false;
                    words.reset();
                    while (words.incrementToken()) {
                        found |= expression.run(token.toString());
                    }
                    words.end();
                    return found;
                } catch (IOException e) {
                    throw new AssertionError(e);
                }
            }
            if (query instanceof WildcardQueryBuilder) {
                WildcardQueryBuilder wildcard = (WildcardQueryBuilder) query;
                Object value = row.get(field(wildcard.fieldName()));
                StringBuilder regex = new StringBuilder("(?s)");
                String expression = wildcard.value();
                for (int i = 0; i < expression.length(); i++) {
                    char ch = expression.charAt(i);
                    if (ch == '\\' && i + 1 < expression.length()) {
                        regex.append(Pattern.quote(expression.substring(++i, i + 1)));
                    } else if (ch == '*') {
                        regex.append(".*");
                    } else if (ch == '?') {
                        regex.append('.');
                    } else {
                        regex.append(Pattern.quote(String.valueOf(ch)));
                    }
                }
                if (value instanceof Collection) { for(Object x : (Collection<?>)value) if(Pattern.matches(regex.toString(),String.valueOf(x))) return true; return false; }
                return value != null && Pattern.matches(regex.toString(), String.valueOf(value));
            }
            throw new AssertionError("Unexpected ES predicate " + query.getClass().getName());
        }

        static boolean term(Map<String, Object> row, String field, Object wanted) {
            Object value = row.get(field(field));
            return value != null && Objects.equals(String.valueOf(value), String.valueOf(wanted));
        }

        static String field(String field) {
            return field.endsWith(".keyword") ? field.substring(0, field.length() - 8) : field;
        }

        static Map<String, Object> object(Object value) {
            return new LinkedHashMap<>(JSON.parseObject(JSON.toJSONString(value)));
        }

        <T> T read(Map<String, Object> row, Class<T> type) {
            return row == null ? null : JSON.parseObject(JSON.toJSONString(row), type);
        }
    }
}
