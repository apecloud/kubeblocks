"""Build the outer kubeblocks e2e matrix before calling apecloud-cd."""

import json
import os
import sys

# Terraform uses the original five release groups.
RELEASE_TESTS = [
    [
        'yashandb', 'weaviate', 'pgpool', 'oceanbase',
        'orchestrator', 'dolphindb', 'starrocks', 'mogdb',
        'risingwave', 'vault', 'opensearch', 'greptimedb',
        'victoria-metrics',
    ],
    [
        'orioledb', 'oceanbase-proxy', 'victoria-logs', 'minio',
        'foundationdb', 'rustfs', 'camellia-redis-proxy', 'polardb-pg',
        'tidb', 'loki', 'rabbitmq', 'influxdb',
        'zookeeper',
    ],
    [
        'milvus', 'damengdb', 'kingbase', 'seaweedfs',
        'etcd', 'vanilla-pg', 'greatdb', 'mssql',
        'nebula', 'gaussdb', 'oceanbase-ent', 'oceanbase-ocp',
        'oceanbase-pingan', 'tdengine', 'valkey',
    ],
    [
        'kafka', 'qdrant', 'doris', 'starrocks-ent',
        'asmysql', 'asmysql-orc', 'asmysql-proxy', 'asmysql-orc-proxy',
        'clickhouse', 'selectdb', 'pulsar', 'nacos',
        'apecloud-mysql',
    ],
    [
        'hadoop', 'he3sql', 'hive', 'redis',
        'postgresql', 'redis-cluster', 'postgresql-etcd', 'mongodb',
        'mongodb-shard', 'rocketmq', 'oracle', 'elasticsearch',
        'mariadb',
    ],
]

SLOTS = [f'cluster-{i}' for i in range(1, 5)]


def release_groups(mode):
    original = RELEASE_TESTS
    names = [name for group in original for name in group]
    if list(map(len, original)) != [13, 13, 15, 13, 13]:
        raise ValueError('Incomplete e2e release groups')
    if len(set(names)) != len(names) or any(not name or '|' in name for name in names):
        raise ValueError('Invalid or duplicate release test')

    groups = original
    if mode == 'existing':
        if SLOTS != [f'cluster-{i}' for i in range(1, 5)]:
            raise ValueError('Expected cluster-1 through cluster-4 in order')
        # Fill each slot from the front of the next group, preserving release order.
        first, second, third, fourth, fifth = original
        groups = [
            first + second[:4],
            second[4:] + third[:8],
            third[8:] + fourth[:10],
            fourth[10:] + fifth,
        ]
        if [name for group in groups for name in group] != names:
            raise ValueError('Existing groups must preserve release order and coverage')
    return [{'group': f'group-{i}', 'prefix': f'g{i}',
             'cluster-id': SLOTS[i - 1] if mode == 'existing' else '',
             'test-type': '|'.join(group)}
            for i, group in enumerate(groups, 1)]


def prepare(env):
    mode = env.get('CLUSTER_MODE', 'existing')
    release_branch = env.get('RELEASE_BRANCH', '')
    slot = env.get('EXISTING_CLUSTER_ID', 'cluster-1')
    if mode not in ('existing', 'terraform'):
        raise ValueError('Invalid CLUSTER_MODE')
    if slot not in SLOTS:
        raise ValueError('Invalid EXISTING_CLUSTER_ID')
    if not release_branch:
        return [{'group': 'single', 'prefix': 'single',
                 'cluster-id': slot if mode == 'existing' else '',
                 'test-type': env.get('TEST_TYPE', '')}]

    if release_branch != 'main':
        raise ValueError('This release configuration requires RELEASE_BRANCH=main')
    if slot != 'cluster-1' or env.get('TEST_TYPE'):
        raise ValueError('Release groups cannot be overridden by single-run inputs')
    return release_groups(mode)


if __name__ == '__main__':
    try:
        print('groups=' + json.dumps({'include': prepare(os.environ)}))
    except ValueError as error:
        sys.exit(str(error))
