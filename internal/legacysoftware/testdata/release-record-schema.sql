-- This table is referenced by the release mapper and absent from the bootstrap DDL.
CREATE TABLE ops_softversion_release_operarecord_t (
    id varchar(50) PRIMARY KEY,
    app_name varchar(255), appid varchar(100), micro_version_id varchar(100),
    micro_service varchar(255), file_name varchar(255), change_content text,
    version_type varchar(100), version_no varchar(100), four_type varchar(100),
    four_number varchar(100), change_app varchar(100), tag varchar(255), implementor varchar(100),
    release_time varchar(255), release_status integer, status_update_time timestamp(6),
    name_cn varchar(255), prod_name_cn varchar(255), sub_prod_name_cn varchar(255), file_url varchar(1024)
);
