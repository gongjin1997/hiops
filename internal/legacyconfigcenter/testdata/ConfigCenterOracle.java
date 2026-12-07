package legacyconfigcenter.oracle;

import com.huawei.it.roma.liveops.app.common.CommonHelp;
import com.huawei.it.roma.liveops.app.config.CommonConfig;
import com.huawei.it.roma.liveops.app.config.RuntimeConfig;
import com.huawei.it.roma.liveops.app.controller.ManagerConfigsController;
import com.huawei.it.roma.liveops.app.controller.MetaDataController;
import com.huawei.it.roma.liveops.app.controller.MonitorDataController;
import com.huawei.it.roma.liveops.app.dto.MetaDataDao;
import com.huawei.it.roma.liveops.app.dto.OpsConfigGroupLabelDao;
import com.huawei.it.roma.liveops.app.dto.OpsConfigLabelDao;
import com.huawei.it.roma.liveops.app.dto.OpsConfigParamsDao;
import com.huawei.it.roma.liveops.app.dto.OpsMonitorViewDao;
import com.huawei.it.roma.liveops.bean.encrypt.Aes3WorkKeyConfig;
import com.huawei.it.roma.liveops.bean.exception.CommonExceptionHandler;
import com.huawei.roma.utils.security.AesCryptUtil;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.Executor;
import org.apache.http.HttpHost;
import org.elasticsearch.client.RestClient;
import org.elasticsearch.client.RestHighLevelClient;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.web.context.WebServerInitializedEvent;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.context.annotation.Primary;
import org.springframework.context.event.EventListener;

@SpringBootConfiguration
@EnableAutoConfiguration
@Import({
  ManagerConfigsController.class, MetaDataController.class, MonitorDataController.class,
  CommonExceptionHandler.class, CommonHelp.class, CommonConfig.class, RuntimeConfig.class,
  OpsConfigLabelDao.class, OpsConfigParamsDao.class, OpsConfigGroupLabelDao.class,
  MetaDataDao.class, OpsMonitorViewDao.class
})
public class ConfigCenterOracle {
  public static void main(String[] args) throws Exception {
    System.out.println("ORACLE_AES=" + AesCryptUtil.encryptAes("java-密码", "0123456789abcdef".getBytes(StandardCharsets.UTF_8), new byte[16]));
    SpringApplication.run(ConfigCenterOracle.class, args);
  }

  @EventListener
  public void port(WebServerInitializedEvent event) {
    System.out.println("ORACLE_PORT=" + event.getWebServer().getPort());
  }

  @Bean
  RestHighLevelClient restHighLevelClient() {
    return new RestHighLevelClient(RestClient.builder(new HttpHost(
      "127.0.0.1", Integer.parseInt(System.getProperty("oracle.port")), "http")));
  }

  @Bean
  Aes3WorkKeyConfig workKey() {
    return new Aes3WorkKeyConfig() {
      @Override public void init() {
        setWorkKey("0123456789abcdef");
      }
    };
  }

  @Bean
  @Primary
  Executor oracleExecutor() {
    return Runnable::run;
  }
}
