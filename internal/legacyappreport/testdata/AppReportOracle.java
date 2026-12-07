package legacyappreport.oracle;

import com.huawei.it.roma.liveops.app.common.CommonHelp;
import com.huawei.it.roma.liveops.app.controller.DeployAppController;
import com.huawei.it.roma.liveops.app.controller.ResourceStackController;
import com.huawei.it.roma.liveops.app.dao.AppModelDao;
import com.huawei.it.roma.liveops.app.dao.AppModelJobDao;
import com.huawei.it.roma.liveops.app.dao.OpenServerDao;
import com.huawei.it.roma.liveops.app.dao.ResourceStackDao;
import com.huawei.it.roma.liveops.app.utils.SpringContextUtils;
import com.huawei.it.roma.liveops.common.es.EsBaseDao;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Paths;
import org.apache.catalina.Context;
import org.apache.catalina.startup.Tomcat;
import org.apache.http.HttpHost;
import org.elasticsearch.client.RestClient;
import org.elasticsearch.client.RestHighLevelClient;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.data.elasticsearch.core.ElasticsearchRestTemplate;
import org.springframework.web.context.support.AnnotationConfigWebApplicationContext;
import org.springframework.web.servlet.DispatcherServlet;
import org.springframework.web.servlet.config.annotation.EnableWebMvc;

// Register only the released controllers, DAOs and transport for these reports.
// Their Elasticsearch client uses the Go test's loopback search responder.
public final class AppReportOracle {
    @Configuration
    @EnableWebMvc
    public static class Controllers {
        @Bean public DeployAppController deployAppController() {
            return new DeployAppController();
        }

        @Bean public ResourceStackController resourceStackController() {
            return new ResourceStackController();
        }

        @Bean public SpringContextUtils springContextUtils() {
            return new SpringContextUtils();
        }
    }

    private static void inject(Class<?> owner, String name, Object value, Object target) throws Exception {
        Field field = owner.getDeclaredField(name);
        field.setAccessible(true);
        field.set(target, value);
    }

    private static CommonHelp common(ElasticsearchRestTemplate template) throws Exception {
        CommonHelp help = new CommonHelp();
        help.modelDao = new AppModelDao();
        help.jobDao = new AppModelJobDao();
        help.openServerDao = new OpenServerDao();
        help.resourceStackDao = new ResourceStackDao();
        inject(EsBaseDao.class, "template", template, help.modelDao);
        inject(EsBaseDao.class, "template", template, help.jobDao);
        inject(EsBaseDao.class, "template", template, help.openServerDao);
        inject(ResourceStackDao.class, "elasticsearchTemplate", template, help.resourceStackDao);
        return help;
    }

    public static void main(String[] args) throws Exception {
        int searchPort = Integer.parseInt(args[0]);
        try (RestHighLevelClient search = new RestHighLevelClient(
                RestClient.builder(new HttpHost("127.0.0.1", searchPort, "http")))) {
            CommonHelp help = common(new ElasticsearchRestTemplate(search));
            AnnotationConfigWebApplicationContext web = new AnnotationConfigWebApplicationContext();
            web.addBeanFactoryPostProcessor(factory -> factory.registerSingleton("commonHelp", help));
            web.register(Controllers.class);

            Tomcat http = new Tomcat();
            http.setBaseDir(args[1]);
            http.setPort(0);
            http.getConnector().setProperty("address", "127.0.0.1");
            Context context = http.addContext("/liveops/opsAppDeploy", args[1]);
            Tomcat.addServlet(context, "reports", new DispatcherServlet(web)).setLoadOnStartup(1);
            context.addServletMappingDecoded("/", "reports");
            http.start();
            Files.write(Paths.get(args[2]), Integer.toString(http.getConnector().getLocalPort())
                    .getBytes(StandardCharsets.US_ASCII));
            http.getServer().await();
        }
    }
}
