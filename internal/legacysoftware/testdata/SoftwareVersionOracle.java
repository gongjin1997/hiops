package legacysoftware.oracle;

import com.amazonaws.services.s3.model.S3ObjectSummary;
import com.github.pagehelper.PageInterceptor;
import com.github.pagehelper.autoconfigure.PageHelperAutoConfiguration;
import com.huawei.it.roma.liveops.app.all.mapper.salt.FileInfoMapper;
import com.huawei.it.roma.liveops.app.all.mapper.software.SoftwareVersionMapper;
import com.huawei.it.roma.liveops.app.all.mapper.software.SoftversionReleaseOperaRcordMapper;
import com.huawei.it.roma.liveops.app.all.mapper.software.SoftVersionPackageRelationsMapper;
import com.huawei.it.roma.liveops.app.config.CommonCfg;
import com.huawei.it.roma.liveops.app.config.CommonHelp;
import com.huawei.it.roma.liveops.app.config.S3Config;
import com.huawei.it.roma.liveops.app.controller.softstore.SoftwareVersionController;
import com.huawei.it.roma.liveops.app.controller.softstore.SoftversionReleaseOperaRcordController;
import com.huawei.it.roma.liveops.app.service.salt.S3Service;
import com.huawei.it.roma.liveops.bean.exception.CommonExceptionHandler;
import java.lang.reflect.Proxy;
import java.util.*;
import javax.sql.DataSource;
import org.apache.ibatis.session.SqlSessionFactory;
import org.mybatis.spring.SqlSessionFactoryBean;
import org.mybatis.spring.SqlSessionTemplate;
import org.springframework.beans.factory.config.InstantiationAwareBeanPostProcessor;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.web.context.WebServerInitializedEvent;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.event.EventListener;
import org.springframework.core.io.ClassPathResource;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

@SpringBootConfiguration
@EnableAutoConfiguration(exclude = PageHelperAutoConfiguration.class)
@Import({SoftwareVersionController.class, SoftversionReleaseOperaRcordController.class, CommonExceptionHandler.class})
public class SoftwareVersionOracle {
    public static void main(String[] args) {
        SpringApplication.run(SoftwareVersionOracle.class, args);
    }

    @EventListener
    public void port(WebServerInitializedEvent event) {
        System.out.println("ORACLE_PORT=" + event.getWebServer().getPort());
    }

    @Bean
    static InstantiationAwareBeanPostProcessor keepOnlyUsedCommonCfgFields() {
        return new InstantiationAwareBeanPostProcessor() {
            @Override public boolean postProcessAfterInstantiation(Object bean, String name) {
                return !(bean instanceof CommonCfg);
            }
        };
    }

    @Bean
    DataSource dataSource() {
        DriverManagerDataSource source = new DriverManagerDataSource(
            System.getProperty("oracle.jdbc"), "oracle_runner", System.getenv("ORACLE_DB_PASSWORD"));
        source.setDriverClassName("org.opengauss.Driver");
        return source;
    }

    @Bean
    SqlSessionFactory sqlSessionFactory(DataSource source) throws Exception {
        SqlSessionFactoryBean builder = new SqlSessionFactoryBean();
        builder.setDataSource(source);
        builder.setMapperLocations(
            new ClassPathResource("mybatis/software/SoftwareVersionMapper.xml"),
            new ClassPathResource("mybatis/software/SoftversionReleaseOperaRecordMapper.xml"),
            new ClassPathResource("mybatis/software/SoftVersionPackageRelationsMapper.xml"),
            new ClassPathResource("mybatis/file/FileMapper.xml"));
        PageInterceptor interceptor = new PageInterceptor();
        Properties settings = new Properties();
        settings.setProperty("helperDialect", "mysql");
        settings.setProperty("reasonable", "true");
        settings.setProperty("supportMethodsArguments", "true");
        settings.setProperty("params", "count=countSql");
        settings.setProperty("returnPageInfo", "check");
        interceptor.setProperties(settings);
        builder.setPlugins(interceptor);
        return builder.getObject();
    }

    @Bean
    CommonCfg commonCfg(SqlSessionFactory factory) {
        SqlSessionTemplate session = new SqlSessionTemplate(factory);
        CommonCfg result = new CommonCfg();
        result.softwareVersionMapper = session.getMapper(SoftwareVersionMapper.class);
        result.softversionReleaseOperaRcordMapper = session.getMapper(SoftversionReleaseOperaRcordMapper.class);
        result.softVersionPackageRelationsMapper = session.getMapper(SoftVersionPackageRelationsMapper.class);
        result.fileInfoMapper = session.getMapper(FileInfoMapper.class);
        result.s3Config = new S3Config();
        result.s3Config.setSources("archive");
        result.s3Config.setNasPath("/tmp/");
        result.commonHelp = new CommonHelp();
        Set<String> objectKeys = new HashSet<>(Arrays.asList("tenant/archive/v1/pkg.zip", "tenant/archive/v2/pkg.zip"));
        result.s3Service = (S3Service) Proxy.newProxyInstance(
            S3Service.class.getClassLoader(), new Class<?>[]{S3Service.class}, (self, method, args) -> {
            if (method.getName().equals("getFileList")) {
                List<S3ObjectSummary> objects = new ArrayList<>();
                for (String key : objectKeys) {
                    if (key.startsWith((String) args[0])) {
                        S3ObjectSummary object = new S3ObjectSummary();
                        object.setKey(key); object.setSize(12); object.setLastModified(new Date(0)); objects.add(object);
                    }
                }
                return objects;
            }
            if (method.getName().equals("delectPackage")) {
                objectKeys.remove(args[0]);
                System.out.println("ORACLE_DELETE=" + args[0]);
                return null;
            }
            throw new AssertionError(method.getName());
        });
        return result;
    }
}
