-- gGo 若依复刻 · SQLite 种子库（对齐 RuoYi-Vue ry_vX sql 的 sys_* 核心表）
-- 约定：软删 status '0'正常 '1'停用；del_flag '0'存在 '2'删除；时间存 unix 秒。
PRAGMA journal_mode = WAL;

CREATE TABLE IF NOT EXISTS sys_dept (
  dept_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  parent_id   INTEGER NOT NULL DEFAULT 0,
  ancestors   TEXT    NOT NULL DEFAULT '',
  dept_name   TEXT    NOT NULL,
  order_num   INTEGER NOT NULL DEFAULT 0,
  leader      TEXT    NOT NULL DEFAULT '',
  phone       TEXT    NOT NULL DEFAULT '',
  email       TEXT    NOT NULL DEFAULT '',
  status      TEXT    NOT NULL DEFAULT '0',
  del_flag    TEXT    NOT NULL DEFAULT '0',
  create_by   TEXT    NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT    NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_dept_parent ON sys_dept(parent_id);

CREATE TABLE IF NOT EXISTS sys_user (
  user_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  dept_id     INTEGER NOT NULL DEFAULT 0,
  user_name   TEXT    NOT NULL UNIQUE,
  nick_name   TEXT    NOT NULL DEFAULT '',
  user_type   TEXT    NOT NULL DEFAULT '00',
  email       TEXT    NOT NULL DEFAULT '',
  phonenumber TEXT    NOT NULL DEFAULT '',
  sex         TEXT    NOT NULL DEFAULT '0',
  avatar      TEXT    NOT NULL DEFAULT '',
  password    TEXT    NOT NULL,
  status      TEXT    NOT NULL DEFAULT '0',
  del_flag    TEXT    NOT NULL DEFAULT '0',
  login_ip    TEXT    NOT NULL DEFAULT '',
  login_date  INTEGER NOT NULL DEFAULT 0,
  create_by   TEXT    NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT    NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0,
  remark      TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_user_dept ON sys_user(dept_id);

CREATE TABLE IF NOT EXISTS sys_role (
  role_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  role_name   TEXT    NOT NULL,
  role_key    TEXT    NOT NULL UNIQUE,
  role_sort   INTEGER NOT NULL DEFAULT 0,
  data_scope  TEXT    NOT NULL DEFAULT '1',
  status      TEXT    NOT NULL DEFAULT '0',
  del_flag    TEXT    NOT NULL DEFAULT '0',
  create_by   TEXT    NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT    NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0,
  remark      TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sys_menu (
  menu_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  menu_name   TEXT    NOT NULL,
  parent_id   INTEGER NOT NULL DEFAULT 0,
  order_num   INTEGER NOT NULL DEFAULT 0,
  path        TEXT    NOT NULL DEFAULT '',
  component   TEXT    NOT NULL DEFAULT '',
  query       TEXT    NOT NULL DEFAULT '',
  is_frame    INTEGER NOT NULL DEFAULT 1,
  is_cache    INTEGER NOT NULL DEFAULT 0,
  menu_type   TEXT    NOT NULL DEFAULT '',  -- M目录 C菜单 F按钮
  visible     TEXT    NOT NULL DEFAULT '0',
  status      TEXT    NOT NULL DEFAULT '0',
  perms       TEXT    NOT NULL DEFAULT '',
  icon        TEXT    NOT NULL DEFAULT '#',
  create_by   TEXT    NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT    NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_menu_parent ON sys_menu(parent_id);

CREATE TABLE IF NOT EXISTS sys_user_role (
  user_id INTEGER NOT NULL,
  role_id INTEGER NOT NULL,
  PRIMARY KEY (user_id, role_id)
);

CREATE TABLE IF NOT EXISTS sys_role_menu (
  role_id INTEGER NOT NULL,
  menu_id INTEGER NOT NULL,
  PRIMARY KEY (role_id, menu_id)
);

CREATE TABLE IF NOT EXISTS sys_dict_type (
  dict_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  dict_name   TEXT NOT NULL,
  dict_type   TEXT NOT NULL UNIQUE,
  status      TEXT NOT NULL DEFAULT '0',
  create_by   TEXT NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0,
  remark      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sys_dict_data (
  dict_code   INTEGER PRIMARY KEY AUTOINCREMENT,
  dict_sort   INTEGER NOT NULL DEFAULT 0,
  dict_label  TEXT NOT NULL,
  dict_value  TEXT NOT NULL,
  dict_type   TEXT NOT NULL,
  css_class   TEXT NOT NULL DEFAULT '',
  list_class  TEXT NOT NULL DEFAULT '',
  is_default  TEXT NOT NULL DEFAULT 'N',
  status      TEXT NOT NULL DEFAULT '0',
  create_by   TEXT NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0,
  remark      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_dict_type ON sys_dict_data(dict_type);

CREATE TABLE IF NOT EXISTS sys_config (
  config_id   INTEGER PRIMARY KEY AUTOINCREMENT,
  config_name TEXT NOT NULL,
  config_key  TEXT NOT NULL UNIQUE,
  config_value TEXT NOT NULL DEFAULT '',
  config_type TEXT NOT NULL DEFAULT 'N',
  create_by   TEXT NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0,
  remark      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sys_oper_log (
  oper_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  title       TEXT NOT NULL DEFAULT '',
  business_type INTEGER NOT NULL DEFAULT 0,
  method      TEXT NOT NULL DEFAULT '',
  request_method TEXT NOT NULL DEFAULT '',
  oper_name   TEXT NOT NULL DEFAULT '',
  oper_url    TEXT NOT NULL DEFAULT '',
  oper_ip     TEXT NOT NULL DEFAULT '',
  oper_param  TEXT NOT NULL DEFAULT '',
  json_result TEXT NOT NULL DEFAULT '',
  status      INTEGER NOT NULL DEFAULT 0,
  error_msg   TEXT NOT NULL DEFAULT '',
  oper_time   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_oper_time ON sys_oper_log(oper_time);

-- 登录日志（对齐 RuoYi sys_logininfor；status '0'=成功 '1'=失败，走 sys_common_status 字典）
CREATE TABLE IF NOT EXISTS sys_logininfor (
  info_id       INTEGER PRIMARY KEY AUTOINCREMENT,
  user_name     TEXT NOT NULL DEFAULT '',
  ipaddr        TEXT NOT NULL DEFAULT '',
  login_location TEXT NOT NULL DEFAULT '',
  browser       TEXT NOT NULL DEFAULT '',
  os            TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL DEFAULT '0',
  msg           TEXT NOT NULL DEFAULT '',
  login_time    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_logininfor_time ON sys_logininfor(login_time);
INSERT OR IGNORE INTO sys_logininfor (info_id, user_name, ipaddr, login_location, browser, os, status, msg, login_time) VALUES
 (1, 'admin', '127.0.0.1', '内网IP', 'Chrome 12', 'macOS', '0', '登录成功', 1733700000),
 (2, 'ry',    '127.0.0.1', '内网IP', 'Chrome 12', 'macOS', '0', '登录成功', 1733700001),
 (3, 'admin', '192.168.1.50', '内网IP', 'Firefox', 'Windows 10', '1', '密码错误', 1733700002);

CREATE TABLE IF NOT EXISTS sys_post (
  post_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  post_code   TEXT NOT NULL,
  post_name   TEXT NOT NULL,
  post_sort   INTEGER NOT NULL DEFAULT 0,
  status      TEXT NOT NULL DEFAULT '0',
  remark      TEXT NOT NULL DEFAULT '',
  create_by   TEXT NOT NULL DEFAULT '',
  create_time INTEGER NOT NULL DEFAULT 0,
  update_by   TEXT NOT NULL DEFAULT '',
  update_time INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS sys_user_post (
  user_id INTEGER NOT NULL,
  post_id INTEGER NOT NULL,
  PRIMARY KEY (user_id, post_id)
);

CREATE TABLE IF NOT EXISTS sys_role_dept (
  role_id INTEGER NOT NULL,
  dept_id INTEGER NOT NULL,
  PRIMARY KEY (role_id, dept_id)
);

CREATE TABLE IF NOT EXISTS sys_notice (
  notice_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  notice_title  TEXT NOT NULL DEFAULT '',
  notice_type   TEXT NOT NULL DEFAULT '1',
  notice_content TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL DEFAULT '0',
  create_by     TEXT NOT NULL DEFAULT '',
  create_time   INTEGER NOT NULL DEFAULT 0,
  update_by     TEXT NOT NULL DEFAULT '',
  update_time   INTEGER NOT NULL DEFAULT 0,
  remark        TEXT NOT NULL DEFAULT ''
);

-- ---- 种子数据（对齐 RuoYi 默认库）----
INSERT OR IGNORE INTO sys_dept (dept_id, parent_id, ancestors, dept_name, order_num, leader, status, create_time) VALUES
 (100, 0, '0', '若依科技', 0, '若依', '0', 1733700000),
 (101, 100, '0,100', '深圳总公司', 1, '若依', '0', 1733700000),
 (102, 100, '0,100', '长沙分公司', 2, '若依', '0', 1733700000),
 (103, 101, '0,100,101', '研发部门', 1, '若依', '0', 1733700000),
 (104, 101, '0,100,101', '市场部门', 2, '若依', '0', 1733700000);

-- admin 密码 admin123 的 bcrypt（cost 10，与 RuoYi BCryptPasswordEncoder 同源算法）
INSERT OR IGNORE INTO sys_user (user_id, dept_id, user_name, nick_name, password, status, create_time, remark) VALUES
 (1, 103, 'admin', '若依管理员', '$2a$10$7JB720yubVSZvUI0rEqK/.VqGOZTH.ulu33dHOiBE8ByOhJIrdAu2', '0', 1733700000, '管理员（内置不可删）'),
 (2, 104, 'ry',    '若依',       '$2a$10$7JB720yubVSZvUI0rEqK/.VqGOZTH.ulu33dHOiBE8ByOhJIrdAu2', '0', 1733700000, '测试用户');

INSERT OR IGNORE INTO sys_role (role_id, role_name, role_key, role_sort, data_scope, status, remark, create_time) VALUES
 (1, '若依管理员', 'admin',       1, '1', '0', '管理员（全部权限）', 1733700000),
 (2, '普通角色',   'common',      2, '2', '0', '普通用户（只读演示）', 1733700000);

INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (1,1), (2,2);

INSERT OR IGNORE INTO sys_post (post_id, post_code, post_name, post_sort, status, remark, create_time) VALUES
 (1, 'ceo',  '董事长',  1, '0', '', 1733700000),
 (2, 'se',   '项目经理', 2, '0', '', 1733700000),
 (3, 'hr',   '人力资源', 3, '0', '', 1733700000),
 (4, 'user', '普通员工', 4, '0', '', 1733700000);

INSERT OR IGNORE INTO sys_user_post (user_id, post_id) VALUES (1,1);

INSERT OR IGNORE INTO sys_notice (notice_id, notice_title, notice_type, notice_content, status, create_by, create_time) VALUES
 (1, '温馨提醒：gGo 若依后端已接入官方前端', '1', '<p>登录、用户/角色/菜单/部门/岗位/字典/参数等接口已打通。</p>', '0', 'admin', 1733700000);

INSERT OR IGNORE INTO sys_menu (menu_id, menu_name, parent_id, order_num, path, component, menu_type, perms, icon, status, create_time) VALUES
 (1, '系统管理', 0, 1, 'system', '', 'M', '', 'system',  '0', 1733700000),
 (100, '用户管理', 1, 1, 'user',  'system/user/index',  'C', 'system:user:list',    'user',   '0', 1733700000),
 (101, '角色管理', 1, 2, 'role',  'system/role/index',  'C', 'system:role:list',    'peoples','0', 1733700000),
 (102, '菜单管理', 1, 3, 'menu',  'system/menu/index',  'C', 'system:menu:list',    'tree-table','0', 1733700000),
 (103, '部门管理', 1, 4, 'dept',  'system/dept/index',  'C', 'system:dept:list',    'tree',   '0', 1733700000),
 (104, '岗位管理', 1, 5, 'post',  'system/post/index',  'C', 'system:post:list',    'post',   '0', 1733700000),
 (105, '字典管理', 1, 6, 'dict',  'system/dict/index',  'C', 'system:dict:list',    'dict',   '0', 1733700000),
 (106, '参数设置', 1, 7, 'config','system/config/index','C', 'system:config:list',  'edit',   '0', 1733700000),
 (107, '操作日志', 1, 8, 'operlog','monitor/operlog/index','C','monitor:operlog:list','form',  '0', 1733700000),
 -- 用户管理按钮（100 的子按钮）
 (1001, '用户查询', 100, 1, '', '', 'F', 'system:user:query',   '#', '0', 1733700000),
 (1002, '用户新增', 100, 2, '', '', 'F', 'system:user:add',     '#', '0', 1733700000),
 (1003, '用户修改', 100, 3, '', '', 'F', 'system:user:edit',    '#', '0', 1733700000),
 (1004, '用户删除', 100, 4, '', '', 'F', 'system:user:remove',  '#', '0', 1733700000),
 (1007, '重置密码', 100, 7, '', '', 'F', 'system:user:resetPwd','#', '0', 1733700000),
 -- 角色/菜单/部门/字典/参数/操作日志按钮（其余模块的 F 子按钮）
 (1101, '角色查询', 101, 1, '', '', 'F', 'system:role:query',   '#', '0', 1733700000),
 (1102, '角色新增', 101, 2, '', '', 'F', 'system:role:add',     '#', '0', 1733700000),
 (1103, '角色修改', 101, 3, '', '', 'F', 'system:role:edit',    '#', '0', 1733700000),
 (1104, '角色删除', 101, 4, '', '', 'F', 'system:role:remove',  '#', '0', 1733700000),
 (1111, '菜单查询', 102, 1, '', '', 'F', 'system:menu:query',   '#', '0', 1733700000),
 (1112, '菜单新增', 102, 2, '', '', 'F', 'system:menu:add',     '#', '0', 1733700000),
 (1113, '菜单修改', 102, 3, '', '', 'F', 'system:menu:edit',    '#', '0', 1733700000),
 (1114, '菜单删除', 102, 4, '', '', 'F', 'system:menu:remove',  '#', '0', 1733700000),
 (1121, '部门查询', 103, 1, '', '', 'F', 'system:dept:query',   '#', '0', 1733700000),
 (1122, '部门新增', 103, 2, '', '', 'F', 'system:dept:add',     '#', '0', 1733700000),
 (1123, '部门修改', 103, 3, '', '', 'F', 'system:dept:edit',    '#', '0', 1733700000),
 (1124, '部门删除', 103, 4, '', '', 'F', 'system:dept:remove',  '#', '0', 1733700000),
 (1131, '字典查询', 105, 1, '', '', 'F', 'system:dict:query',   '#', '0', 1733700000),
 (1132, '字典新增', 105, 2, '', '', 'F', 'system:dict:add',     '#', '0', 1733700000),
 (1133, '字典修改', 105, 3, '', '', 'F', 'system:dict:edit',    '#', '0', 1733700000),
 (1134, '字典删除', 105, 4, '', '', 'F', 'system:dict:remove',  '#', '0', 1733700000),
 (1141, '参数查询', 106, 1, '', '', 'F', 'system:config:query', '#', '0', 1733700000),
 (1142, '参数新增', 106, 2, '', '', 'F', 'system:config:add',   '#', '0', 1733700000),
 (1143, '参数修改', 106, 3, '', '', 'F', 'system:config:edit',  '#', '0', 1733700000),
 (1144, '参数删除', 106, 4, '', '', 'F', 'system:config:remove','#', '0', 1733700000),
 (1041, '岗位查询', 104, 1, '', '', 'F', 'system:post:query',   '#', '0', 1733700000),
 (1042, '岗位新增', 104, 2, '', '', 'F', 'system:post:add',     '#', '0', 1733700000),
 (1043, '岗位修改', 104, 3, '', '', 'F', 'system:post:edit',    '#', '0', 1733700000),
 (1044, '岗位删除', 104, 4, '', '', 'F', 'system:post:remove',  '#', '0', 1733700000),
 (1151, '日志删除', 107, 1, '', '', 'F', 'monitor:operlog:remove','#', '0', 1733700000),
 (108,  '登录日志', 1, 9, 'logininfor','monitor/logininfor/index','C','monitor:logininfor:list','log', '0', 1733700000),
 (1161, '登录查询', 108, 1, '', '', 'F', 'monitor:logininfor:query', '#', '0', 1733700000),
 (1162, '登录删除', 108, 2, '', '', 'F', 'monitor:logininfor:remove', '#', '0', 1733700000),
 (1165, '解锁账户', 108, 5, '', '', 'F', 'monitor:logininfor:unlock', '#', '0', 1733700000),
 (109,  '通知公告', 1, 10, 'notice','system/notice/index','C','system:notice:list','message', '0', 1733700000),
 (1171, '公告查询', 109, 1, '', '', 'F', 'system:notice:query',  '#', '0', 1733700000),
 (1172, '公告新增', 109, 2, '', '', 'F', 'system:notice:add',    '#', '0', 1733700000),
 (1173, '公告修改', 109, 3, '', '', 'F', 'system:notice:edit',   '#', '0', 1733700000),
 (1174, '公告删除', 109, 4, '', '', 'F', 'system:notice:remove', '#', '0', 1733700000);

INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES (1,1),(1,100),(1,101),(1,102),(1,103),(1,104),(1,105),(1,106),(1,107),(1,108),(1,109),(1,1001),(1,1002),(1,1003),(1,1004),(1,1007),(1,1101),(1,1102),(1,1103),(1,1104),(1,1111),(1,1112),(1,1113),(1,1114),(1,1121),(1,1122),(1,1123),(1,1124),(1,1131),(1,1132),(1,1133),(1,1134),(1,1141),(1,1142),(1,1143),(1,1144),(1,1041),(1,1042),(1,1043),(1,1044),(1,1151),(1,1161),(1,1162),(1,1165),(1,1171),(1,1172),(1,1173),(1,1174);

-- 普通角色（role 2）：只读演示授权（对齐若依原版 ry_vX 种子——普通角色可查询各子系统列表/详情，不可增删改）。
-- 缺此组授权时 ry 登录后任何 RequirePerm 路由一律 403（2026-12-10 深测发现并修复）。
INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES
 (2,1),(2,100),(2,101),(2,102),(2,103),(2,104),(2,105),(2,106),(2,107),(2,108),(2,109),
 (2,1001),(2,1101),(2,1111),(2,1121),(2,1131),(2,1141),(2,1041),(2,1151),(2,1161),(2,1171);

INSERT OR IGNORE INTO sys_dict_type (dict_id, dict_name, dict_type, status, create_time, remark) VALUES
 (1, '用户性别', 'sys_user_sex', '0', 1733700000, '用户性别列表'),
 (2, '菜单状态', 'sys_show_hide', '0', 1733700000, '菜单状态列表'),
 (3, '系统开关', 'sys_normal_disable', '0', 1733700000, '系统开关列表');

INSERT OR IGNORE INTO sys_dict_data (dict_code, dict_sort, dict_label, dict_value, dict_type, list_class, is_default, status, create_time) VALUES
 (1, 1, '男',   '0', 'sys_user_sex', '',        'Y', '0', 1733700000),
 (2, 2, '女',   '1', 'sys_user_sex', '',        'N', '0', 1733700000),
 (3, 3, '未知', '2', 'sys_user_sex', '',        'N', '0', 1733700000),
 (4, 1, '显示', '0', 'sys_show_hide','primary', 'Y', '0', 1733700000),
 (5, 2, '隐藏', '1', 'sys_show_hide','danger',  'N', '0', 1733700000),
 (6, 1, '正常', '0', 'sys_normal_disable','primary','Y','0', 1733700000),
 (7, 2, '停用', '1', 'sys_normal_disable','danger','N','0', 1733700000),
 (8, 1, '成功', '0', 'sys_common_status','success','Y','0', 1733700000),
 (9, 2, '失败', '1', 'sys_common_status','danger', 'N','0', 1733700000);

INSERT OR IGNORE INTO sys_config (config_id, config_name, config_key, config_value, config_type, create_time, remark) VALUES
 (1, '主框架页-默认主题样式', 'sys.index.skinName',      'skin-blue',   'Y', 1733700000, '蓝色 skin-blue'),
 (2, '用户管理-密码初始化',   'sys.user.initPassword',   '123456',      'Y', 1733700000, '初始化密码 123456');
