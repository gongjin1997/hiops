import java.lang.reflect.Field;
import java.nio.file.Path;
import java.util.Collections;

import com.huawei.it.roma.liveops.model.config.ModelS3Config;
import com.huawei.it.roma.liveops.model.entity.deploy.DeployConfigEntity;
import com.huawei.it.roma.liveops.model.extern.csb.CsbGlobalParamRest;
import com.huawei.it.roma.liveops.model.extern.iam.IamTokenRest;
import com.huawei.it.roma.liveops.model.mapper.deploy.DeployConfigDao;

/** Injects only the synthetic dictionary and loopback CSB identity and endpoint. */
public final class KittingOracleModelConfig {
    public static ModelS3Config create(Path root, String endpoint, String service) throws Exception {
        ModelS3Config config = new ModelS3Config();
        set(config, "deployConfigDao", java.lang.reflect.Proxy.newProxyInstance(config.getClass().getClassLoader(),
            new Class<?>[]{DeployConfigDao.class}, (o, m, a) -> {
                String key = (String)a[0];
                String value;
                if ("obs.config.from".equals(key)) value = "iac";
                else if ("storageType".equals(key)) value = endpoint.isEmpty() ? "SFS" : "OBS";
                else if ("envConfig_mountDirPath".equals(key)) value = root.toString();
                else return null;
                DeployConfigEntity row = new DeployConfigEntity();
                row.setValue(value);
                return row;
            }));
        CsbGlobalParamRest csb = new CsbGlobalParamRest();
        set(csb, "listUrl", service + "/csb?appid=oracle-control");
        set(csb, "iamTokenRest", new IamTokenRest() {
            @Override public java.util.Map<String,String> getHeaders() {
                return Collections.singletonMap("X-Oracle", "config-fixture");
            }
        });
        set(config, "csbGlobalParamRest", csb);
        String[][] fields = {
            {"appid","oracle-app"}, {"hostName","Global.obs-endpoint"}, {"accessKeyName","Global.hcs-ak"},
            {"secretKeyName","Global.hcs-sk"}, {"bucketName","envConfig_targetBucket"}, {"storageType","storageType"},
            {"mountDirPath","envConfig_mountDirPath"}, {"cachePathName","envConfig_cachePath"},
            {"sourceDirPath","envConfig_sourceDirPath"}, {"targetDirPath","envConfig_targetDirPath"},
            {"sourceBucket","envConfig_sourceBucket"}, {"ruleSetId","envConfig_ruleSetId"},
            {"imageRepo","envConfig_imageRepo"}, {"imageOrga","envConfig_imageOrga"}
        };
        for (String[] pair : fields) set(config,pair[0],pair[1]);
        return config;
    }

    private static void set(Object target, String name, Object value) throws Exception {
        Class<?> owner = target instanceof ModelS3Config ? ModelS3Config.class : CsbGlobalParamRest.class;
        Field f = owner.getDeclaredField(name);
        f.setAccessible(true);
        f.set(target,value);
    }
}
